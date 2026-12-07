package state

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

var (
	ErrExecutionLocked = errors.New("workspace has an unfinished execution run")
	ErrExecutionState  = errors.New("execution transition is not permitted")
)

type RunID int64

type OperationStatus string

const (
	OperationPending    OperationStatus = "pending"
	OperationStarted    OperationStatus = "started"
	OperationApplied    OperationStatus = "applied"
	OperationNotApplied OperationStatus = "not_applied"
	OperationUnknown    OperationStatus = "unknown"
	OperationPartial    OperationStatus = "partial"
	OperationSkipped    OperationStatus = "skipped"
)

// OperationIntent identifies an exact native operation without storing its
// payload. The caller computes the digest from the approved operation.
type OperationIntent struct {
	Device   intent.ResourceID
	Resource intent.ResourceID
	Digest   Digest
}

// ExecutionRun is the writer handle for a run. Reopening the store never
// reissues this handle. Copies still share the same journal transitions.
type ExecutionRun struct {
	store *Store
	id    RunID
}

func (r ExecutionRun) ID() RunID { return r.id }

// BeginExecution locks the workspace and every device within it. This lock
// coordinates a single local state directory. The plan must be registered.
// Acquire the lock before checking live preconditions.
func (s *Store) BeginExecution(ctx context.Context, plan Digest) (ExecutionRun, error) {
	return s.beginExecution(ctx, plan, 0, Digest{})
}

func (s *Store) beginExecution(ctx context.Context, plan Digest, source RunID, sourcePlan Digest) (ExecutionRun, error) {
	if plan == (Digest{}) {
		return ExecutionRun{}, ErrInvalidRecord
	}
	var id int64
	err := s.Update(ctx, func(w *Write) error {
		var locked bool
		if err := w.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM execution_run WHERE finished_at IS NULL)").Scan(&locked); err != nil {
			return err
		}
		if locked {
			return ErrExecutionLocked
		}
		var interrupted bool
		if err := w.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_run
			WHERE plan_digest = ? AND interrupted_at IS NOT NULL)`, plan[:]).Scan(&interrupted); err != nil {
			return err
		}
		if interrupted {
			return ErrExecutionState
		}
		var recoveryOf sql.NullInt64
		if source != 0 {
			if err := w.checkRecoverySource(source, sourcePlan); err != nil {
				return err
			}
			recoveryOf = sql.NullInt64{Int64: int64(source), Valid: true}
		}
		result, err := w.tx.ExecContext(ctx, "INSERT INTO execution_run (plan_digest, created_at, recovery_of) VALUES (?, ?, ?)", plan[:], journalTime(), recoveryOf)
		if err != nil {
			return err
		}
		id, err = result.LastInsertId()
		return err
	})
	if err != nil {
		return ExecutionRun{}, err
	}
	return ExecutionRun{store: s, id: RunID(id)}, nil
}

// Prepare records the ordered intents once, after preflight has approved the
// operations. A failed preparation leaves the run unprepared.
func (r ExecutionRun) Prepare(ctx context.Context, operations []OperationIntent) error {
	if len(operations) == 0 {
		return ErrInvalidRecord
	}
	return r.update(ctx, func(w *Write) error {
		if err := changeExecution(w.tx.ExecContext(ctx, `
			UPDATE execution_run SET prepared = 1
			WHERE id = ? AND prepared = 0 AND interrupted_at IS NULL AND finished_at IS NULL`, r.id)); err != nil {
			return err
		}
		for position, op := range operations {
			device, err := deviceKey(w.workspace, op.Device)
			if err != nil {
				return err
			}
			resource, err := resourceKey(w.workspace, op.Resource)
			if err != nil {
				return err
			}
			if op.Digest == (Digest{}) {
				return ErrInvalidRecord
			}
			if _, err := w.tx.ExecContext(ctx, `
				INSERT INTO execution_operation (run_id, position, device, resource, intent_digest)
				VALUES (?, ?, ?, ?, ?)`, r.id, position, device, resource, op.Digest[:]); err != nil {
				return err
			}
		}
		return nil
	})
}

// StartOperation commits a started record before the caller may dispatch the
// matching intent. Any error means the caller must withhold the write.
func (r ExecutionRun) StartOperation(ctx context.Context, position int, digest Digest) error {
	return r.update(ctx, func(w *Write) error {
		return changeExecution(w.tx.ExecContext(ctx, `
			UPDATE execution_operation SET status = 'started', started_at = ?
			WHERE run_id = ? AND position = ? AND intent_digest = ? AND status = 'pending'
				AND run_id IN (SELECT id FROM execution_run WHERE interrupted_at IS NULL AND finished_at IS NULL)
				AND NOT EXISTS (SELECT 1 FROM execution_operation WHERE run_id = ? AND status IN ('unknown', 'partial'))`,
			journalTime(), r.id, position, digest[:], r.id))
	})
}

// RecordOutcome stores the observed result of a started operation. Uncertain
// results stop new dispatches while other in-flight operations can report back.
func (r ExecutionRun) RecordOutcome(ctx context.Context, position int, outcome OperationStatus) error {
	switch outcome {
	case OperationApplied, OperationNotApplied, OperationUnknown, OperationPartial:
	default:
		return ErrInvalidRecord
	}
	return r.update(ctx, func(w *Write) error {
		return changeExecution(w.tx.ExecContext(ctx, `
			UPDATE execution_operation SET status = ?, result_at = ?
			WHERE run_id = ? AND position = ? AND status = 'started'
				AND run_id IN (SELECT id FROM execution_run WHERE interrupted_at IS NULL AND finished_at IS NULL)`,
			outcome, journalTime(), r.id, position))
	})
}

// Finish releases a run with known outcomes and marks undispatched intents skipped.
func (r ExecutionRun) Finish(ctx context.Context) error {
	return r.update(ctx, func(w *Write) error {
		return w.finishExecution(r.id, false)
	})
}

// Interrupt blocks further dispatch. Workers must stop before calling it.
// In-flight records without a committed outcome become unknown.
func (r ExecutionRun) Interrupt(ctx context.Context) error {
	return r.update(ctx, func(w *Write) error {
		return interruptRun(ctx, w.tx, r.id)
	})
}

// ReconcileOperation records a verified outcome and its evidence reference on
// an interrupted run. The caller verifies the evidence against the exact
// operation before recording it. The original uncertain result is retained.
func (s *Store) ReconcileOperation(ctx context.Context, run RunID, position int, outcome OperationStatus, evidence Digest) error {
	if (outcome != OperationApplied && outcome != OperationNotApplied) || evidence == (Digest{}) {
		return ErrInvalidRecord
	}
	return s.Update(ctx, func(w *Write) error {
		return changeExecution(w.tx.ExecContext(ctx, `
			UPDATE execution_operation SET reconciled_status = ?, reconciled_at = ?, evidence_digest = ?
			WHERE run_id = ? AND position = ? AND status IN ('unknown', 'partial') AND reconciled_at IS NULL
				AND run_id IN (SELECT id FROM execution_run WHERE interrupted_at IS NOT NULL AND finished_at IS NULL)`,
			outcome, journalTime(), evidence[:], run, position))
	})
}

// ReleaseInterrupted releases the lock after each uncertain operation has a
// verified result. An interrupted run cannot resume dispatch.
func (s *Store) ReleaseInterrupted(ctx context.Context, run RunID) error {
	return s.Update(ctx, func(w *Write) error {
		return w.finishExecution(run, true)
	})
}

func (r ExecutionRun) update(ctx context.Context, update func(*Write) error) error {
	if r.store == nil {
		return ErrExecutionState
	}
	return r.store.Update(ctx, update)
}

func (w *Write) finishExecution(id RunID, interrupted bool) error {
	now := journalTime()
	err := changeExecution(w.tx.ExecContext(w.ctx, `
		UPDATE execution_run SET finished_at = ?
		WHERE id = ? AND recovery_of IS NULL AND finished_at IS NULL AND (interrupted_at IS NOT NULL) = ?
			AND NOT EXISTS (SELECT 1 FROM execution_operation WHERE run_id = ?
				AND (status = 'started' OR (status IN ('unknown', 'partial') AND reconciled_at IS NULL)))`,
		now, id, interrupted, id))
	if err != nil {
		return err
	}
	return w.skipPending(id, now)
}

func (w *Write) skipPending(id RunID, now string) error {
	_, err := w.tx.ExecContext(w.ctx, `
		UPDATE execution_operation SET status = 'skipped', result_at = ?
		WHERE run_id = ? AND status = 'pending'`, now, id)
	return err
}

func recoverInterruptedRun(ctx context.Context, tx *sql.Tx) error {
	var id RunID
	err := tx.QueryRowContext(ctx, "SELECT id FROM execution_run WHERE finished_at IS NULL AND interrupted_at IS NULL").Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return interruptRun(ctx, tx, id)
}

func interruptRun(ctx context.Context, tx *sql.Tx, id RunID) error {
	now := journalTime()
	err := changeExecution(tx.ExecContext(ctx, `
		UPDATE execution_run SET interrupted_at = ?,
			recovery_status = CASE WHEN recovery_of IS NOT NULL THEN 'needs_intervention' END
		WHERE id = ? AND interrupted_at IS NULL AND finished_at IS NULL`, now, id))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE execution_operation SET status = 'unknown', result_at = ?
		WHERE run_id = ? AND status = 'started'`, now, id)
	return err
}

func changeExecution(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrExecutionState
	}
	return err
}

func journalTime() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
