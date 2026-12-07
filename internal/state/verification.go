package state

import (
	"context"
	"database/sql"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

type VerificationStatus string

const (
	VerificationPass    VerificationStatus = "pass"
	VerificationFail    VerificationStatus = "fail"
	VerificationUnknown VerificationStatus = "unknown"
)

type ExecutionVerification struct {
	Run        RunID
	Position   int
	Device     intent.ResourceID
	Resource   intent.ResourceID
	Field      intent.ManagedField
	SnapshotID int64
	Status     VerificationStatus
	CheckedAt  time.Time
}

// RecordVerification attaches the readback result to a finished operation.
// The caller checks the exact plan and compares normalized field values.
func (s *Store) RecordVerification(ctx context.Context, result ExecutionVerification) error {
	device, err := deviceKey(s.workspace, result.Device)
	if err != nil {
		return err
	}
	resource, err := resourceKey(s.workspace, result.Resource)
	if err != nil {
		return err
	}
	checkedAt, err := timestamp(result.CheckedAt)
	if err != nil || result.Run <= 0 || result.Position < 0 || result.SnapshotID < 0 ||
		!intent.SupportsManagedField(result.Resource.Kind, result.Field) {
		return ErrInvalidRecord
	}
	switch result.Status {
	case VerificationPass, VerificationFail:
		if result.SnapshotID <= 0 {
			return ErrInvalidRecord
		}
	case VerificationUnknown:
	default:
		return ErrInvalidRecord
	}
	return s.Update(ctx, func(w *Write) error {
		var end, adoption string
		var later bool
		if err := w.tx.QueryRowContext(ctx, `SELECT run.finished_at, claim.claimed_at,
			EXISTS(SELECT 1 FROM execution_operation AS later WHERE later.run_id > run.id
				AND later.device = op.device AND later.resource = op.resource AND later.started_at IS NOT NULL)
			FROM execution_run AS run JOIN execution_operation AS op ON run.id = op.run_id
			JOIN ownership AS claim ON op.device = claim.device AND op.resource = claim.resource AND claim.field = ?
			WHERE run.id = ? AND op.position = ? AND op.device = ? AND op.resource = ?
				AND run.finished_at IS NOT NULL AND run.interrupted_at IS NULL AND op.status = 'applied'`,
			result.Field, result.Run, result.Position, device, resource).Scan(&end, &adoption, &later); err != nil {
			return classify(err)
		}
		var finished, claimed time.Time
		if finished.UnmarshalText([]byte(end)) != nil || claimed.UnmarshalText([]byte(adoption)) != nil {
			return ErrCorrupt
		}
		if later || finished.Before(claimed) || result.CheckedAt.Before(finished) {
			return ErrExecutionState
		}
		if result.SnapshotID != 0 {
			var captured string
			if err := w.tx.QueryRowContext(ctx, `SELECT snapshot.captured_at FROM snapshot
				JOIN observation_payload ON snapshot.id = observation_payload.snapshot_id
				WHERE snapshot.id = ? AND snapshot.device = ?`, result.SnapshotID, device).Scan(&captured); err != nil {
				return classify(err)
			}
			var observed time.Time
			if observed.UnmarshalText([]byte(captured)) != nil {
				return ErrCorrupt
			}
			if observed.Before(finished) || observed.After(result.CheckedAt) {
				return ErrExecutionState
			}
		}
		snapshot := sql.NullInt64{Int64: result.SnapshotID, Valid: result.SnapshotID != 0}
		_, err := w.tx.ExecContext(ctx, `INSERT INTO execution_verification (run_id, position, field, snapshot_id, status, checked_at)
			VALUES (?, ?, ?, ?, ?, ?)`, result.Run, result.Position, result.Field, snapshot, result.Status, checkedAt)
		return err
	})
}

// VerifiedBaseline returns the most recent passing readback for an owned field.
// Failed and unavailable checks leave the last confirmed baseline intact.
func (s *Store) VerifiedBaseline(ctx context.Context, claim Ownership) (int64, error) {
	device, err := deviceKey(s.workspace, claim.Device)
	if err != nil {
		return 0, err
	}
	resource, err := resourceKey(s.workspace, claim.Resource)
	if err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var id int64
	var checkedAt time.Time
	var raw string
	err = s.db.QueryRowContext(ctx, `SELECT v.snapshot_id, v.checked_at FROM execution_verification AS v
		JOIN execution_operation AS op ON v.run_id = op.run_id AND v.position = op.position
		WHERE v.status = 'pass' AND op.device = ? AND op.resource = ? AND v.field = ?
		ORDER BY v.run_id DESC, v.id DESC LIMIT 1`, device, resource, claim.Field).Scan(&id, &raw)
	if err != nil {
		return 0, classify(err)
	}
	if checkedAt.UnmarshalText([]byte(raw)) != nil {
		return 0, ErrCorrupt
	}
	if checkedAt.Before(claim.ClaimedAt) {
		return 0, ErrNotFound
	}
	return id, nil
}
