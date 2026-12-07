package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type ExecutionRecord struct {
	ID            RunID
	Plan          Digest
	Prepared      bool
	CreatedAt     time.Time
	InterruptedAt time.Time
	FinishedAt    time.Time
	RecoveryOf    RunID
	Recovery      RecoveryStatus
}

type ExecutionJournal struct {
	ExecutionRecord
	Operations []JournalOperation
}

type JournalOperation struct {
	OperationIntent
	Position         int
	Status           OperationStatus
	StartedAt        time.Time
	ResultAt         time.Time
	Reconciled       OperationStatus
	ReconciledAt     time.Time
	Evidence         Digest
	ReadbackSnapshot int64
	Readback         OperationStatus
}

// UnfinishedExecution returns the ID of the run holding the workspace lock.
func (s *Store) UnfinishedExecution(ctx context.Context) (RunID, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var id RunID
	err := s.db.QueryRowContext(ctx, "SELECT id FROM execution_run WHERE finished_at IS NULL").Scan(&id)
	return id, classify(err)
}

const executionRecordColumns = `id, plan_digest, prepared, created_at, interrupted_at, finished_at, recovery_of, recovery_status`

// ExecutionRecords lists run metadata in descending ID order. A nonzero
// before value selects only earlier runs. It does not read operation payloads.
func (s *Store) ExecutionRecords(ctx context.Context, before RunID, limit int) ([]ExecutionRecord, error) {
	if before < 0 || limit <= 0 {
		return nil, ErrInvalidRecord
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	query := `SELECT ` + executionRecordColumns + ` FROM execution_run`
	var args []any
	if before != 0 {
		query += ` WHERE id < ?`
		args = append(args, before)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	var records []ExecutionRecord
	for rows.Next() {
		record, err := readExecutionRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, classify(rows.Err())
}

// ExecutionJournal reads the run and operation records in one snapshot.
func (s *Store) ExecutionJournal(ctx context.Context, id RunID) (ExecutionJournal, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ExecutionJournal{}, classify(err)
	}
	defer tx.Rollback()

	run, err := readExecutionRecord(tx.QueryRowContext(ctx, `SELECT `+executionRecordColumns+` FROM execution_run WHERE id = ?`, id))
	if err != nil {
		return ExecutionJournal{}, err
	}
	record := ExecutionJournal{ExecutionRecord: run}

	rows, err := tx.QueryContext(ctx, `
		SELECT position, device, resource, intent_digest, status, started_at, result_at,
			reconciled_status, reconciled_at, evidence_digest, readback_snapshot, readback_status
		FROM execution_operation WHERE run_id = ? ORDER BY position`, id)
	if err != nil {
		return ExecutionJournal{}, classify(err)
	}
	defer rows.Close()
	for rows.Next() {
		op, err := readJournalOperation(s, rows)
		if err != nil {
			return ExecutionJournal{}, classify(err)
		}
		if op.Position != len(record.Operations) || !record.Prepared {
			return ExecutionJournal{}, ErrCorrupt
		}
		record.Operations = append(record.Operations, op)
	}
	if err := rows.Err(); err != nil {
		return ExecutionJournal{}, classify(err)
	}
	return record, nil
}

func readExecutionRecord(row interface{ Scan(...any) error }) (ExecutionRecord, error) {
	var record ExecutionRecord
	var plan []byte
	var created string
	var interrupted, finished sql.NullString
	var recoveryOf sql.NullInt64
	var recoveryStatus sql.NullString
	if err := row.Scan(&record.ID, &plan, &record.Prepared, &created, &interrupted, &finished, &recoveryOf, &recoveryStatus); err != nil {
		return ExecutionRecord{}, classify(err)
	}
	if len(plan) != len(record.Plan) || record.CreatedAt.UnmarshalText([]byte(created)) != nil ||
		!readJournalTime(&record.InterruptedAt, interrupted) || !readJournalTime(&record.FinishedAt, finished) {
		return ExecutionRecord{}, ErrCorrupt
	}
	copy(record.Plan[:], plan)
	record.RecoveryOf, record.Recovery = RunID(recoveryOf.Int64), RecoveryStatus(recoveryStatus.String)
	return record, nil
}

func readJournalOperation(s *Store, rows *sql.Rows) (JournalOperation, error) {
	var op JournalOperation
	var device, resource string
	var digest, evidence []byte
	var started, result, reconciled, resolution, readback sql.NullString
	var snapshot sql.NullInt64
	err := rows.Scan(&op.Position, &device, &resource, &digest, &op.Status, &started, &result, &resolution, &reconciled, &evidence,
		&snapshot, &readback)
	if err != nil {
		return JournalOperation{}, err
	}
	if len(digest) != len(op.Digest) || (resolution.Valid && len(evidence) != len(op.Evidence)) ||
		json.Unmarshal([]byte(device), &op.Device) != nil || json.Unmarshal([]byte(resource), &op.Resource) != nil ||
		!readJournalTime(&op.StartedAt, started) || !readJournalTime(&op.ResultAt, result) ||
		!readJournalTime(&op.ReconciledAt, reconciled) {
		return JournalOperation{}, ErrCorrupt
	}
	if key, err := deviceKey(s.workspace, op.Device); err != nil || key != device {
		return JournalOperation{}, ErrCorrupt
	}
	if key, err := resourceKey(s.workspace, op.Resource); err != nil || key != resource {
		return JournalOperation{}, ErrCorrupt
	}
	copy(op.Digest[:], digest)
	copy(op.Evidence[:], evidence)
	op.Reconciled = OperationStatus(resolution.String)
	op.ReadbackSnapshot, op.Readback = snapshot.Int64, OperationStatus(readback.String)
	return op, nil
}

func readJournalTime(dst *time.Time, value sql.NullString) bool {
	return !value.Valid || (dst.UnmarshalText([]byte(value.String)) == nil && !dst.IsZero())
}
