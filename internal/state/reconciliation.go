package state

import (
	"context"
	"time"
)

// OperationReadback links a verified effect to its stored observation.
type OperationReadback struct {
	Position int
	Snapshot int64
	Outcome  OperationStatus
}

// ResolveInterrupted records verified readback and releases the workspace in
// one transaction. Callers must establish that outstanding device requests
// have settled and check every supplied observation against the exact plan.
// Recovery stays marked as needing intervention and cannot be replayed.
func (s *Store) ResolveInterrupted(ctx context.Context, run RunID, settledAt time.Time, readbacks []OperationReadback) error {
	if run <= 0 || settledAt.IsZero() || settledAt.After(time.Now()) {
		return ErrInvalidRecord
	}
	return s.Update(ctx, func(w *Write) error {
		var interrupted time.Time
		var raw string
		var recovery bool
		if err := w.tx.QueryRowContext(ctx, `SELECT interrupted_at, recovery_of IS NOT NULL
			FROM execution_run WHERE id = ? AND interrupted_at IS NOT NULL AND finished_at IS NULL`, run).
			Scan(&raw, &recovery); err != nil {
			return classify(err)
		}
		if err := interrupted.UnmarshalText([]byte(raw)); err != nil {
			return ErrCorrupt
		}
		if settledAt.Before(interrupted) {
			return ErrExecutionState
		}
		now := journalTime()
		for _, readback := range readbacks {
			if err := w.recordReadback(run, recovery, settledAt, now, readback); err != nil {
				return err
			}
		}
		if err := changeExecution(w.tx.ExecContext(ctx, `UPDATE execution_run SET finished_at = ? WHERE id = ?
			AND NOT EXISTS (SELECT 1 FROM execution_operation WHERE run_id = ? AND (
				status = 'started' OR (status IN ('unknown', 'partial') AND reconciled_at IS NULL)
				OR (? AND started_at IS NOT NULL AND readback_snapshot IS NULL)))`, now, run, run, recovery)); err != nil {
			return err
		}
		return w.skipPending(run, now)
	})
}

func (w *Write) recordReadback(run RunID, recovery bool, settledAt time.Time, now string, readback OperationReadback) error {
	if readback.Position < 0 || readback.Snapshot <= 0 ||
		(readback.Outcome != OperationApplied && readback.Outcome != OperationNotApplied) {
		return ErrInvalidRecord
	}
	var captured string
	var digest []byte
	if err := w.tx.QueryRowContext(w.ctx, `SELECT snapshot.captured_at, snapshot.digest
		FROM execution_operation AS op JOIN snapshot ON op.device = snapshot.device
		JOIN observation_payload ON snapshot.id = observation_payload.snapshot_id
		WHERE op.run_id = ? AND op.position = ? AND snapshot.id = ?`, run, readback.Position, readback.Snapshot).
		Scan(&captured, &digest); err != nil {
		return classify(err)
	}
	var capturedAt time.Time
	if capturedAt.UnmarshalText([]byte(captured)) != nil || len(digest) != len(Digest{}) {
		return ErrCorrupt
	}
	if !capturedAt.After(settledAt) || capturedAt.After(time.Now()) {
		return ErrExecutionState
	}
	return changeExecution(w.tx.ExecContext(w.ctx, `
		UPDATE execution_operation SET readback_snapshot = ?, readback_status = ?,
			reconciled_status = CASE WHEN status IN ('unknown', 'partial') AND reconciled_at IS NULL THEN ? ELSE reconciled_status END,
			evidence_digest = CASE WHEN status IN ('unknown', 'partial') AND reconciled_at IS NULL THEN ? ELSE evidence_digest END,
			reconciled_at = CASE WHEN status IN ('unknown', 'partial') AND reconciled_at IS NULL THEN ? ELSE reconciled_at END
		WHERE run_id = ? AND position = ? AND readback_snapshot IS NULL AND (
			(status IN ('unknown', 'partial') AND reconciled_at IS NULL) OR (? AND started_at IS NOT NULL))`,
		readback.Snapshot, readback.Outcome, readback.Outcome, digest, now, run, readback.Position, recovery))
}
