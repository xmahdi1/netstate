package state

import "context"

type RecoveryStatus string

const (
	RecoveryRecovered         RecoveryStatus = "recovered"
	RecoveryNeedsIntervention RecoveryStatus = "needs_intervention"
)

// BeginRecovery reserves the workspace for a separate, approved plan. A
// later apply or a recovery that already attempted writes invalidates the
// source. A refused preflight can be followed by a newly approved plan.
func (s *Store) BeginRecovery(ctx context.Context, plan Digest, source RunID, sourcePlan Digest) (ExecutionRun, error) {
	if source <= 0 || sourcePlan == (Digest{}) || sourcePlan == plan {
		return ExecutionRun{}, ErrInvalidRecord
	}
	return s.beginExecution(ctx, plan, source, sourcePlan)
}

func (w *Write) checkRecoverySource(source RunID, plan Digest) error {
	var eligible bool
	err := w.tx.QueryRowContext(w.ctx, `
		SELECT EXISTS (
			SELECT 1 FROM execution_run AS source
			WHERE source.id = ? AND source.plan_digest = ? AND source.recovery_of IS NULL
				AND source.prepared = 1 AND source.finished_at IS NOT NULL AND source.interrupted_at IS NULL
				AND EXISTS (SELECT 1 FROM execution_operation WHERE run_id = source.id AND status = 'applied')
				AND NOT EXISTS (
					SELECT 1 FROM execution_run AS later WHERE later.id > source.id AND (
						later.recovery_of IS NOT source.id OR EXISTS (
							SELECT 1 FROM execution_operation WHERE run_id = later.id AND started_at IS NOT NULL
						)
					)
				)
		)`, source, plan[:]).Scan(&eligible)
	if err != nil {
		return err
	}
	if !eligible {
		return ErrExecutionState
	}
	return nil
}

// CompleteRecovery releases the lock after independent readback confirms all
// restored fields. Every approved operation must have a confirmed result.
func (r ExecutionRun) CompleteRecovery(ctx context.Context) error {
	return r.update(ctx, func(w *Write) error {
		return changeExecution(w.tx.ExecContext(ctx, `
			UPDATE execution_run SET recovery_status = 'recovered', finished_at = ?
			WHERE id = ? AND recovery_of IS NOT NULL AND interrupted_at IS NULL AND finished_at IS NULL
				AND EXISTS (SELECT 1 FROM execution_operation WHERE run_id = ?)
				AND NOT EXISTS (SELECT 1 FROM execution_operation WHERE run_id = ? AND status IS NOT 'applied')`,
			journalTime(), r.id, r.id, r.id))
	})
}

// FailRecovery records an unsuccessful recovery. If dispatch may have begun,
// retain the lock for explicit intervention even when replies were received.
func (r ExecutionRun) FailRecovery(ctx context.Context) error {
	return r.update(ctx, func(w *Write) error {
		var started bool
		if err := w.tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM execution_operation WHERE run_id = ? AND started_at IS NOT NULL)
			FROM execution_run WHERE id = ? AND recovery_of IS NOT NULL AND finished_at IS NULL`, r.id, r.id).Scan(&started); err != nil {
			return err
		}
		if started {
			return interruptRun(ctx, w.tx, r.id)
		}
		now := journalTime()
		if err := changeExecution(w.tx.ExecContext(ctx, `
			UPDATE execution_run SET recovery_status = 'needs_intervention', finished_at = ?
			WHERE id = ? AND interrupted_at IS NULL AND finished_at IS NULL`, now, r.id)); err != nil {
			return err
		}
		return w.skipPending(r.id, now)
	})
}
