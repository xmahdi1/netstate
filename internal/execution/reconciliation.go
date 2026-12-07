package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

const reconciliationMaxAge = 15 * time.Minute

type ReconcileRequest struct {
	Run          state.RunID
	Artifact     []byte
	Original     planner.PlanInputs
	Current      planner.PlanInputs
	Key          planner.PlanKey
	SnapshotKeys state.SnapshotKeyProvider
	// SettledAt records the operator's confirmation that old requests have
	// completed or been canceled on the device. Readback must follow it.
	SettledAt time.Time
}

// ReconcileInterrupted uses saved, independent device readback and the exact
// original plan to resolve an interrupted run. It never dispatches, restores,
// or reuses the plan. The journal retains the original results.
func ReconcileInterrupted(ctx context.Context, store *state.Store, req ReconcileRequest) error {
	if store == nil || req.Run <= 0 {
		return state.ErrInvalidRecord
	}
	journal, err := store.ExecutionJournal(ctx, req.Run)
	if err != nil {
		return err
	}
	if journal.InterruptedAt.IsZero() || !journal.FinishedAt.IsZero() {
		return state.ErrExecutionState
	}
	now := time.Now().UTC()
	if req.SettledAt.Before(journal.InterruptedAt) || req.SettledAt.After(now) {
		return manual("confirm that the earlier requests have settled before collecting readback")
	}
	artifact, err := planner.OpenPlanArtifact(req.Artifact, planner.PlanDigest(journal.Plan))
	if err != nil {
		return err
	}
	review, err := artifact.Review()
	if err != nil {
		return err
	}
	if review.PreviewOnly || review.Binding.Workspace != req.Current.Desired.ID ||
		(review.Recovery == nil && journal.RecoveryOf != 0) ||
		(review.Recovery != nil && review.Recovery.Run != journal.RecoveryOf) {
		return planner.ErrPlanMismatch
	}
	if err := artifact.CheckInputs(req.Key, req.Original); err != nil {
		return err
	}
	selected, err := selectReadbacks(review.Changes, journal)
	if err != nil {
		return err
	}
	if len(selected) == 0 {
		return store.ResolveInterrupted(ctx, req.Run, req.SettledAt, nil)
	}
	readbacks, err := collectReadbacks(ctx, store, req, review, selected, now)
	if err != nil {
		return err
	}
	return store.ResolveInterrupted(ctx, req.Run, req.SettledAt, readbacks)
}

type readbackChange struct {
	position int
	change   planner.PlanChange
}

func selectReadbacks(changes []planner.PlanChange, journal state.ExecutionJournal) ([]readbackChange, error) {
	if !journal.Prepared && len(journal.Operations) == 0 {
		return nil, nil
	}
	var selected []readbackChange
	position := 0
	for _, change := range changes {
		for _, action := range change.Native {
			if position >= len(journal.Operations) || !matchesJournalOperation(journal.Operations[position], position, change, action) {
				return nil, planner.ErrPlanMismatch
			}
			op := journal.Operations[position]
			uncertain := (op.Status == state.OperationUnknown || op.Status == state.OperationPartial) && op.ReconciledAt.IsZero()
			if uncertain || (journal.RecoveryOf != 0 && !op.StartedAt.IsZero()) {
				if len(change.Native) != 1 || change.Apply == nil || !reversibleInterface(change) {
					return nil, manual("a started change has no supported readback for reconciliation")
				}
				selected = append(selected, readbackChange{position, change})
			}
			position++
		}
	}
	if position != len(journal.Operations) {
		return nil, planner.ErrPlanMismatch
	}
	return selected, nil
}

func collectReadbacks(ctx context.Context, store *state.Store, req ReconcileRequest, review planner.PlanReview,
	selected []readbackChange, now time.Time) ([]state.OperationReadback, error) {
	fields := make(map[planner.Field]driver.CapabilityRequest, len(selected))
	changes := make([]planner.PlanChange, 0, len(selected))
	for _, item := range selected {
		fields[item.change.Field] = *item.change.Apply
		changes = append(changes, item.change)
	}
	if review.Binding.Mode != intent.ModeScoped || req.Current.Desired.Management.Mode != intent.ModeScoped {
		return nil, manual("readback reconciliation requires scoped management")
	}
	before, err := recoveryObservations(ctx, store, review.Binding.Targets, fields, req.SnapshotKeys, time.Time{}, review.CreatedAt)
	if err != nil {
		return nil, err
	}
	baseline := make(map[planner.Field]json.RawMessage, len(before))
	for field, evidence := range before {
		baseline[field] = evidence.value
	}
	if err := planner.CheckReviewedChanges(req.Key, changes, baseline, req.Original.Desired); err != nil {
		return nil, err
	}
	targets, err := recoveryTargets(req.Original, req.Current, fields)
	if err != nil {
		return nil, err
	}
	after := now.Add(-reconciliationMaxAge)
	if req.SettledAt.After(after) {
		after = req.SettledAt
	}
	current, err := recoveryObservations(ctx, store, targets, fields, req.SnapshotKeys, after, now)
	if err != nil {
		return nil, err
	}
	readbacks := make([]state.OperationReadback, 0, len(selected))
	for _, item := range selected {
		change := item.change
		fresh := current[change.Field]
		if fresh.fingerprint != before[change.Field].fingerprint {
			return nil, manual("the observed device does not match the journaled identity")
		}
		var outcome state.OperationStatus
		switch {
		case bytes.Equal(fresh.value, change.After):
			outcome = state.OperationApplied
		case bytes.Equal(fresh.value, change.Before):
			outcome = state.OperationNotApplied
		default:
			return nil, manual("readback differs from both the original and the intended setting")
		}
		readbacks = append(readbacks, state.OperationReadback{Position: item.position, Snapshot: fresh.snapshot, Outcome: outcome})
	}
	return readbacks, nil
}
