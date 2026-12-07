package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/xmahdi1/netstate/internal/state"
)

const (
	jobTimeout   = 5 * time.Minute
	jobPollDelay = 250 * time.Millisecond
	jobStoreWait = 5 * time.Second
)

// JobRunner executes one claimed job, honoring cancellation between operations.
// The runner returns a safe outcome and nil error when it can determine what happened.
type JobRunner func(context.Context, state.JobWork) (state.JobOutcome, error)

// JobWorkers coordinates cancellation with the durable queue.
type JobWorkers struct {
	store   *state.JobStore
	runner  JobRunner
	mu      sync.Mutex
	running bool
	active  map[string]context.CancelFunc
}

func NewJobWorkers(store *state.JobStore, runner JobRunner) (*JobWorkers, error) {
	if store == nil || runner == nil {
		return nil, state.ErrInvalidRecord
	}
	return &JobWorkers{store: store, runner: runner, active: make(map[string]context.CancelFunc)}, nil
}

// Run starts a bounded pool and joins every worker before returning.
func (p *JobWorkers) Run(ctx context.Context) error {
	p.mu.Lock()
	if p.running {
		p.mu.Unlock()
		return state.ErrBusy
	}
	p.running = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.running = false
		p.mu.Unlock()
	}()

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var group sync.WaitGroup
	var once sync.Once
	var failure error
	for range state.MaxActiveJobs {
		group.Go(func() {
			if err := p.runWorker(ctx); err != nil {
				once.Do(func() { failure = err })
				stop()
			}
		})
	}
	group.Wait()
	return failure
}

func (p *JobWorkers) CancelJob(ctx context.Context, workspaceID, id string) (state.Job, error) {
	job, err := p.store.CancelJob(ctx, workspaceID, id)
	if err != nil {
		return state.Job{}, err
	}
	p.mu.Lock()
	cancel := p.active[job.ID]
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return job, nil
}

func (p *JobWorkers) runWorker(ctx context.Context) error {
	for ctx.Err() == nil {
		work, err := p.store.ClaimJob(ctx)
		switch {
		case err == nil:
			if err := p.runJob(ctx, work); err != nil {
				return err
			}
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, state.ErrNotFound):
			timer := time.NewTimer(jobPollDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
		default:
			return err
		}
	}
	return nil
}

func (p *JobWorkers) runJob(ctx context.Context, work state.JobWork) error {
	runCtx, cancel := context.WithTimeout(ctx, jobTimeout)
	p.mu.Lock()
	p.active[work.ID] = cancel
	p.mu.Unlock()
	defer func() {
		cancel()
		p.mu.Lock()
		delete(p.active, work.ID)
		p.mu.Unlock()
	}()

	// A cancellation can commit between the claim and worker registration.
	readCtx, stopRead := context.WithTimeout(context.WithoutCancel(ctx), jobStoreWait)
	current, err := p.store.Job(readCtx, work.WorkspaceID, work.ID)
	stopRead()
	if err != nil {
		return err
	}
	outcome := state.JobOutcome{State: state.JobCanceled}
	switch {
	case current.State == state.JobCancelRequested:
	case runCtx.Err() != nil:
		outcome = state.JobOutcome{State: state.JobFailed, ProblemCode: "internal_error"}
	default:
		outcome, err = p.runner(runCtx, work)
	}

	finishCtx, stopFinish := context.WithTimeout(context.WithoutCancel(ctx), jobStoreWait)
	defer stopFinish()
	if err != nil {
		outcome = work.Kind.InterruptedOutcome()
		if outcome.State == state.JobFailed {
			switch {
			case errors.Is(runCtx.Err(), context.DeadlineExceeded):
				outcome.ProblemCode = "job_timed_out"
			case errors.Is(runCtx.Err(), context.Canceled):
				current, err = p.store.Job(finishCtx, work.WorkspaceID, work.ID)
				if err != nil {
					return err
				}
				if current.State == state.JobCancelRequested {
					outcome = state.JobOutcome{State: state.JobCanceled}
				}
			}
		}
	}
	err = p.store.FinishJob(finishCtx, work.WorkspaceID, work.ID, outcome)
	if errors.Is(err, state.ErrInvalidRecord) {
		return p.store.FinishJob(finishCtx, work.WorkspaceID, work.ID, work.Kind.InterruptedOutcome())
	}
	return err
}
