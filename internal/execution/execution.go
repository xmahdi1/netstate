// Package execution dispatches authorized changes and records each outcome.
package execution

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

var (
	ErrOptions      = errors.New("invalid execution limits or missing dependencies")
	ErrPrecondition = errors.New("operation preconditions could not be verified")
	ErrNotApplied   = errors.New("operation was not applied")
	ErrReobserve    = errors.New("operation outcome is uncertain; reobserve and reconcile before applying again")
	ErrJournal      = errors.New("could not update the execution journal")
)

// Writer is a trusted adapter bound to enrolled targets and approved write
// capabilities. CheckStep rechecks current state, session identity, and
// applicable write preconditions for the exact native step without changing the
// device. Execute uses the verified channel and makes one attempt. Both methods
// must honor the context so the executor can drain workers before releasing the lock.
type Writer interface {
	CheckStep(context.Context, driver.WritePrecondition) error
	driver.Executor
}

// Options defaults to one writer, a stop after the first failure, and a
// 30-second budget per operation. In-flight operations drain at a stop.
type Options struct {
	MaxParallel      int
	FailureLimit     int
	OperationTimeout time.Duration
	// Independent must establish that both targets can change concurrently
	// given their topology. Missing evidence keeps the targets in separate batches.
	Independent func(a, b intent.ResourceID) bool
	// RecordRun links the journal to an external durable job before dispatch.
	RecordRun func(context.Context, state.RunID) error
}

type Runner struct {
	gate    *preflight.Gate
	store   *state.Store
	writer  Writer
	options Options
}

func New(gate *preflight.Gate, store *state.Store, writer Writer, options Options) (*Runner, error) {
	if gate == nil || store == nil || writer == nil || options.MaxParallel < 0 ||
		options.FailureLimit < 0 || options.OperationTimeout < 0 ||
		(options.MaxParallel > 1 && options.Independent == nil) {
		return nil, ErrOptions
	}
	options.MaxParallel = max(1, options.MaxParallel)
	options.FailureLimit = max(1, options.FailureLimit)
	if options.OperationTimeout == 0 {
		options.OperationTimeout = 30 * time.Second
	}
	return &Runner{gate: gate, store: store, writer: writer, options: options}, nil
}

// Apply locks the workspace before checking device evidence. The exact plan
// must already have been registered in the workspace store. The returned run
// ID can be used to inspect outcomes even when Apply returns an error.
func (r *Runner) Apply(ctx context.Context, approval preflight.Approval, request preflight.Request) (state.RunID, error) {
	plan := approval.PlanID()
	if plan == (planner.PlanDigest{}) || approval.Recovery().Run != 0 {
		return 0, preflight.ErrApproval
	}
	run, err := r.store.BeginExecution(ctx, state.Digest(plan))
	if err != nil {
		return 0, err
	}
	request.Store = r.store
	prepared, err := r.gate.Check(ctx, approval, request)
	if err != nil {
		return run.ID(), finish(ctx, run, false, err)
	}
	steps, err := prepared.Schedule(time.Now())
	if err != nil {
		return run.ID(), finish(ctx, run, false, err)
	}
	return run.ID(), r.applySchedule(ctx, run, steps, prepared.ValidUntil(), prepared.AuthorizeStep)
}

func (r *Runner) applySchedule(ctx context.Context, run state.ExecutionRun, steps []preflight.Step, validUntil time.Time, authorize func(context.Context, int) error) error {
	interrupted, err := r.dispatchSchedule(ctx, run, steps, validUntil, authorize)
	return finish(ctx, run, interrupted, err)
}

func (r *Runner) dispatchSchedule(ctx context.Context, run state.ExecutionRun, steps []preflight.Step, validUntil time.Time, authorize func(context.Context, int) error) (bool, error) {
	intents := make([]state.OperationIntent, len(steps))
	for i, step := range steps {
		intents[i] = state.OperationIntent{
			Device: step.Request.Target.Device, Resource: step.Request.Operation.Resource, Digest: state.Digest(step.Digest),
		}
	}
	if err := run.Prepare(ctx, intents); err != nil {
		return false, errors.Join(ErrJournal, err)
	}
	if r.options.RecordRun != nil {
		if err := r.options.RecordRun(ctx, run.ID()); err != nil {
			return false, errors.Join(ErrJournal, err)
		}
	}

	dispatch, stop := context.WithDeadline(ctx, validUntil)
	defer stop()
	statuses := make([]state.OperationStatus, len(steps))
	var result error
	var interrupted bool
	failures := 0
	for first := 0; first < len(steps); {
		if err := dispatch.Err(); err != nil {
			result = errors.Join(result, err)
			break
		}
		batch := r.batch(steps, statuses, first)
		if len(batch) == 0 {
			break
		}
		results := make([]stepResult, len(batch))
		var workers sync.WaitGroup
		for i, position := range batch {
			workers.Go(func() {
				results[i] = r.applyStep(dispatch, run, position, steps[position], authorize)
			})
		}
		workers.Wait()
		halt := false
		for _, current := range results {
			statuses[current.position] = current.status
			halt = halt || current.halt
			interrupted = interrupted || current.interrupted
			if current.err != nil {
				result = errors.Join(result, current.err)
				failures++
			}
		}
		if halt || failures >= r.options.FailureLimit {
			break
		}
		for first < len(steps) && statuses[first] != "" {
			first++
		}
	}
	return interrupted, result
}

// Batch selection follows the reviewed order among ready operations. Only
// declared-independent targets with no high-risk steps share a batch.
func (r *Runner) batch(steps []preflight.Step, statuses []state.OperationStatus, first int) []int {
	var ready []int
	for position := first; position < len(steps); position++ {
		if statuses[position] != "" {
			continue
		}
		waiting := false
		for _, prerequisite := range steps[position].DependsOn {
			switch statuses[prerequisite] {
			case state.OperationApplied:
			case "":
				waiting = true
			default:
				statuses[position] = state.OperationSkipped
				waiting = true
			}
		}
		if waiting {
			continue
		}
		if r.canBatch(steps, ready, position) {
			ready = append(ready, position)
			if len(ready) == r.options.MaxParallel || steps[position].Risk == planner.RiskHigh {
				break
			}
		}
	}
	return ready
}

func (r *Runner) canBatch(steps []preflight.Step, batch []int, position int) bool {
	candidate := steps[position]
	for _, index := range batch {
		selected := steps[index]
		a, b := candidate.Field.Device, selected.Field.Device
		if a == b || candidate.Risk == planner.RiskHigh || selected.Risk == planner.RiskHigh || !r.options.Independent(a, b) {
			return false
		}
	}
	return true
}

type stepResult struct {
	position    int
	status      state.OperationStatus
	err         error
	halt        bool
	interrupted bool
}

func (r *Runner) applyStep(ctx context.Context, run state.ExecutionRun, position int, step preflight.Step, authorize func(context.Context, int) error) stepResult {
	ctx, cancel := context.WithTimeout(ctx, r.options.OperationTimeout)
	defer cancel()
	result := stepResult{position: position, status: state.OperationSkipped, halt: true}

	if err := ctx.Err(); err != nil {
		result.err = err
		return result
	}
	check := driver.WritePrecondition{
		Request: step.Request, Field: step.Field.Name, NativeIndex: step.NativeIndex,
		Fingerprint: step.Fingerprint, Baseline: bytes.Clone(step.Baseline),
		ReferencesRequired: step.ReferencesRequired, HighRisk: step.Risk == planner.RiskHigh,
	}
	check.Request.Operation.Payload = bytes.Clone(step.Request.Operation.Payload)
	if err := r.writer.CheckStep(ctx, check); err != nil {
		result.err = errors.Join(ErrPrecondition, contextFailure(ctx, err))
		return result
	}
	if err := authorize(ctx, position); err != nil {
		result.err = err
		return result
	}
	if err := ctx.Err(); err != nil {
		result.err = err
		return result
	}
	if err := run.StartOperation(ctx, position, state.Digest(step.Digest)); err != nil {
		// Commit may have succeeded even if its acknowledgement was lost.
		result.err = errors.Join(ErrJournal, err)
		result.interrupted = true
		return result
	}
	if err := ctx.Err(); err != nil {
		result.status, result.err = state.OperationNotApplied, err
	} else {
		mutation, err := r.writer.Execute(ctx, step.Request)
		result.status, result.err = outcome(ctx, mutation, err)
	}
	result.interrupted = result.status == state.OperationUnknown || result.status == state.OperationPartial
	result.halt = result.interrupted
	record, release := journalContext(ctx)
	defer release()
	if err := run.RecordOutcome(record, position, result.status); err != nil {
		result.err = errors.Join(result.err, ErrJournal, ErrReobserve, err)
		result.interrupted = true
		result.halt = true
	}
	return result
}

func outcome(ctx context.Context, result driver.MutationResult, err error) (state.OperationStatus, error) {
	failure := contextFailure(ctx, err)
	switch {
	case result.Outcome == driver.OutcomePartial:
		return state.OperationPartial, errors.Join(ErrReobserve, failure)
	case failure != nil:
		return state.OperationUnknown, errors.Join(ErrReobserve, failure)
	case result.Outcome == driver.OutcomeNotApplied:
		return state.OperationNotApplied, ErrNotApplied
	case result.Outcome == driver.OutcomeApplied && err == nil:
		return state.OperationApplied, nil
	default:
		return state.OperationUnknown, ErrReobserve
	}
}

func contextFailure(ctx context.Context, err error) error {
	if failure := ctx.Err(); failure != nil {
		return failure
	}
	for _, failure := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, failure) {
			return failure
		}
	}
	return nil
}

func finish(ctx context.Context, run state.ExecutionRun, interrupted bool, cause error) error {
	record, release := journalContext(ctx)
	defer release()
	if interrupted {
		if err := run.Interrupt(record); err != nil {
			return errors.Join(cause, ErrJournal, err)
		}
	} else if err := run.Finish(record); err != nil {
		return errors.Join(cause, ErrJournal, err)
	}
	return cause
}

func journalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}
