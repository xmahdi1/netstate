package execution

import (
	"context"
	"errors"
	"time"

	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

type RecoveryResult struct {
	Run       state.RunID
	SourceRun state.RunID
	Status    state.RecoveryStatus
}

// Recover executes a separate approved compensation. Verification happens
// under the same workspace lock. A recovered run is a new journal entry and
// leaves the original failure and operation results intact.
func (r *Runner) Recover(ctx context.Context, approval preflight.Approval, request preflight.Request) (RecoveryResult, error) {
	source := approval.Recovery()
	result := RecoveryResult{SourceRun: source.Run}
	if source.Run <= 0 {
		return result, preflight.ErrApproval
	}
	run, err := r.store.BeginRecovery(ctx, state.Digest(approval.PlanID()), source.Run, state.Digest(source.Plan))
	if err != nil {
		return result, err
	}
	result.Run, result.Status = run.ID(), state.RecoveryNeedsIntervention
	request.Store = r.store
	prepared, err := r.gate.Check(ctx, approval, request)
	if err != nil {
		return result, failRecovery(ctx, run, err)
	}
	steps, err := prepared.Schedule(time.Now())
	if err != nil {
		return result, failRecovery(ctx, run, err)
	}

	compensation := *r
	compensation.options.MaxParallel = 1
	compensation.options.FailureLimit = 1
	interrupted, err := compensation.dispatchSchedule(ctx, run, steps, prepared.ValidUntil(), prepared.AuthorizeStep)
	if err != nil || interrupted {
		return result, failRecovery(ctx, run, err)
	}
	if err := r.gate.VerifyRecovery(ctx, prepared); err != nil {
		return result, failRecovery(ctx, run, err)
	}

	record, release := journalContext(ctx)
	defer release()
	if err := run.CompleteRecovery(record); err != nil {
		return result, failRecovery(ctx, run, errors.Join(ErrJournal, err))
	}
	result.Status = state.RecoveryRecovered
	return result, nil
}

func failRecovery(ctx context.Context, run state.ExecutionRun, cause error) error {
	if cause == nil {
		cause = ErrReobserve
	}
	record, release := journalContext(ctx)
	defer release()
	if err := run.FailRecovery(record); err != nil {
		return errors.Join(ErrManualRecovery, cause, ErrJournal, err)
	}
	return errors.Join(ErrManualRecovery, cause)
}
