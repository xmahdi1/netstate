package execution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

type fixtureWriter struct {
	check func(context.Context, driver.WritePrecondition) error
	write func(context.Context, driver.OperationRequest) (driver.MutationResult, error)
}

func (w fixtureWriter) CheckStep(ctx context.Context, step driver.WritePrecondition) error {
	if w.check != nil {
		return w.check(ctx, step)
	}
	return nil
}

func (w fixtureWriter) Execute(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	return w.write(ctx, request)
}

func TestFailedOperationSkipsDependents(t *testing.T) {
	for _, test := range []struct {
		name        string
		limit       int
		dispatched  []string
		independent state.OperationStatus
	}{
		{"stop at first failure", 1, []string{"first"}, state.OperationSkipped},
		{"continue independent work", 2, []string{"first", "independent"}, state.OperationApplied},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, run := fixtureRun(t)
			steps := []preflight.Step{
				fixtureStep("edge", "first"),
				fixtureStep("core", "second", 0),
				fixtureStep("core", "third", 1),
				fixtureStep("core", "independent"),
			}
			var dispatched []string
			runner := Runner{writer: fixtureWriter{write: func(_ context.Context, req driver.OperationRequest) (driver.MutationResult, error) {
				dispatched = append(dispatched, req.Operation.Kind)
				if req.Operation.Kind == "first" {
					return driver.MutationResult{Outcome: driver.OutcomeNotApplied}, errors.New("private driver detail")
				}
				return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
			}}, options: Options{MaxParallel: 1, FailureLimit: test.limit, OperationTimeout: time.Second}}
			err := runner.applySchedule(t.Context(), run, steps, time.Now().Add(time.Minute), allowStep)
			if !errors.Is(err, ErrNotApplied) || strings.Contains(err.Error(), "private") {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(dispatched, test.dispatched) {
				t.Fatalf("dispatched %v", dispatched)
			}
			assertStatuses(t, store, run.ID(), state.OperationNotApplied, state.OperationSkipped, state.OperationSkipped, test.independent)
		})
	}
}

func TestPartialApplyPreservesEarlierSuccessAndStops(t *testing.T) {
	for _, test := range []struct {
		name         string
		outcome      driver.MutationOutcome
		status       state.OperationStatus
		undispatched state.OperationStatus
		wantErr      error
	}{
		{"second operation rejected", driver.OutcomeNotApplied, state.OperationNotApplied, state.OperationSkipped, ErrNotApplied},
		{"second operation partially applied", driver.OutcomePartial, state.OperationPartial, state.OperationPending, ErrReobserve},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store, run := fixtureRun(t)
			steps := []preflight.Step{
				fixtureStep("edge", "first"),
				fixtureStep("core", "second", 0),
				fixtureStep("core", "third", 1),
			}
			var dispatched []string
			runner := Runner{writer: fixtureWriter{write: func(_ context.Context, req driver.OperationRequest) (driver.MutationResult, error) {
				dispatched = append(dispatched, req.Operation.Kind)
				if req.Operation.Kind == "second" {
					return driver.MutationResult{Outcome: test.outcome}, errors.New("fixture write failure")
				}
				return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
			}}, options: Options{MaxParallel: 1, FailureLimit: 1, OperationTimeout: time.Second}}
			err := runner.applySchedule(ctx, run, steps, time.Now().Add(time.Minute), allowStep)
			if !errors.Is(err, test.wantErr) || !reflect.DeepEqual(dispatched, []string{"first", "second"}) {
				t.Fatalf("partial apply: error %v, dispatched %v", err, dispatched)
			}
			journal := assertStatuses(t, store, run.ID(), state.OperationApplied, test.status, test.undispatched)
			if journal.Operations[0].ResultAt.IsZero() || journal.Operations[1].ResultAt.IsZero() ||
				!journal.Operations[2].StartedAt.IsZero() {
				t.Fatal("journal did not preserve the dispatch boundary")
			}
			if test.outcome == driver.OutcomePartial {
				if journal.InterruptedAt.IsZero() || !journal.FinishedAt.IsZero() {
					t.Fatal("uncertain operation must interrupt the run")
				}
				if _, err := store.BeginExecution(ctx, journal.Plan); !errors.Is(err, state.ErrExecutionLocked) {
					t.Fatalf("uncertain operation allowed another run: %v", err)
				}
			} else if journal.FinishedAt.IsZero() || !journal.InterruptedAt.IsZero() {
				t.Fatal("a confirmed rejection must finish the run")
			}
		})
	}
}

func TestExecutionCancellationAndTimeoutBoundaries(t *testing.T) {
	for _, test := range []struct {
		name       string
		beforeSend bool
		timeout    bool
	}{
		{name: "canceled before send", beforeSend: true},
		{name: "timed out before send", beforeSend: true, timeout: true},
		{name: "canceled during send"},
		{name: "timed out during send", timeout: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, run := fixtureRun(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := func(ctx context.Context) error {
				if !test.timeout {
					cancel()
				}
				<-ctx.Done()
				return ctx.Err()
			}
			dispatched := 0
			runner := Runner{options: Options{MaxParallel: 1, FailureLimit: 1, OperationTimeout: time.Second}}
			if test.timeout {
				runner.options.OperationTimeout = 150 * time.Millisecond
			}
			runner.writer = fixtureWriter{
				check: func(ctx context.Context, _ driver.WritePrecondition) error {
					if test.beforeSend {
						return stop(ctx)
					}
					return nil
				},
				write: func(ctx context.Context, _ driver.OperationRequest) (driver.MutationResult, error) {
					dispatched++
					return driver.MutationResult{}, stop(ctx)
				},
			}
			steps := []preflight.Step{fixtureStep("edge", "first"), fixtureStep("core", "second")}
			err := runner.applySchedule(ctx, run, steps, time.Now().Add(time.Minute), allowStep)
			cause := context.Canceled
			if test.timeout {
				cause = context.DeadlineExceeded
			}
			if !errors.Is(err, cause) {
				t.Fatalf("execution returned %v, want %v", err, cause)
			}
			if test.beforeSend {
				if dispatched != 0 || !errors.Is(err, ErrPrecondition) {
					t.Fatalf("dispatched %d before preconditions, error %v", dispatched, err)
				}
				assertStatuses(t, store, run.ID(), state.OperationSkipped, state.OperationSkipped)
				if _, err := store.UnfinishedExecution(t.Context()); !errors.Is(err, state.ErrNotFound) {
					t.Fatalf("an undispatched run holds the lock: %v", err)
				}
				return
			}
			if dispatched != 1 || !errors.Is(err, ErrReobserve) {
				t.Fatalf("dispatched %d during failure, error %v", dispatched, err)
			}
			journal := assertStatuses(t, store, run.ID(), state.OperationUnknown, state.OperationPending)
			if journal.InterruptedAt.IsZero() {
				t.Fatal("uncertain write did not interrupt the run")
			}
			if _, err := store.BeginExecution(t.Context(), journal.Plan); !errors.Is(err, state.ErrExecutionLocked) {
				t.Fatalf("uncertain write allowed a new run: %v", err)
			}
		})
	}
}

func TestBatchRequiresIndependenceAndAvoidsHighRiskAndSameTarget(t *testing.T) {
	steps := []preflight.Step{
		fixtureStep("edge", "first"),
		fixtureStep("edge", "same-device"),
		fixtureStep("peer", "redundant-peer"),
		fixtureStep("core", "high-risk"),
		fixtureStep("core", "independent"),
		fixtureStep("other", "dependent", 0),
	}
	steps[3].Risk = planner.RiskHigh
	runner := Runner{options: Options{MaxParallel: 3, Independent: func(a, b intent.ResourceID) bool {
		return a.Name != "peer" && b.Name != "peer"
	}}}
	if batch := runner.batch(steps, make([]state.OperationStatus, len(steps)), 0); !reflect.DeepEqual(batch, []int{0, 4}) {
		t.Fatalf("unsafe batch selection: %v", batch)
	}
}

func TestIndependentTargetsDispatchInParallelAndDrainTogether(t *testing.T) {
	store, run := fixtureRun(t)
	steps := []preflight.Step{
		fixtureStep("edge", "first"),
		fixtureStep("core", "second"),
		fixtureStep("other", "third", 0),
	}
	entered := make(chan string, 3)
	release := make(chan struct{})
	runner := Runner{writer: fixtureWriter{write: func(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
		entered <- request.Operation.Kind
		select {
		case <-release:
		case <-ctx.Done():
			return driver.MutationResult{}, ctx.Err()
		}
		return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
	}}, options: Options{MaxParallel: 2, FailureLimit: 1, OperationTimeout: 3 * time.Second,
		Independent: func(_, _ intent.ResourceID) bool { return true }}}
	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() { result <- runner.applySchedule(ctx, run, steps, time.Now().Add(time.Minute), allowStep) }()
	defer func() {
		close(release)
		if err := <-result; err != nil {
			t.Error(err)
		}
	}()
	names := make(map[string]bool)
	for range 2 {
		select {
		case name := <-entered:
			names[name] = true
		case <-ctx.Done():
			t.Fatal("writers did not enter the same batch")
		}
	}
	if !names["first"] || !names["second"] {
		t.Fatalf("unexpected writers: %v", names)
	}
	assertStatuses(t, store, run.ID(), state.OperationStarted, state.OperationStarted, state.OperationPending)
}

func fixtureStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.Open(t.Context(), filepath.Join(t.TempDir(), "state"), "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func fixtureRun(t *testing.T) (*state.Store, state.ExecutionRun) {
	t.Helper()
	store := fixtureStore(t)
	digest := sha256.Sum256([]byte("fixture plan"))
	record := state.Plan{Digest: digest, CreatedAt: time.Now()}
	if err := store.Update(t.Context(), func(w *state.Write) error { return w.RecordPlan(record) }); err != nil {
		t.Fatal(err)
	}
	run, err := store.BeginExecution(t.Context(), digest)
	if err != nil {
		t.Fatal(err)
	}
	return store, run
}

func fixtureStep(device, name string, dependsOn ...int) preflight.Step {
	target := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: intent.Name(device)}}
	resource := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "uplink"}}
	return preflight.Step{
		Field: planner.Field{Device: target, Resource: resource, Name: "mtu"},
		Risk:  planner.RiskMedium, DependsOn: dependsOn, Digest: sha256.Sum256([]byte(name)),
		Request: driver.OperationRequest{Target: driver.Target{Device: target},
			Operation: driver.NativeOperation{Resource: resource, Kind: name, Payload: json.RawMessage(`{"mtu":1500}`)}},
	}
}

func assertStatuses(t *testing.T, store *state.Store, run state.RunID, want ...state.OperationStatus) state.ExecutionJournal {
	t.Helper()
	journal, err := store.ExecutionJournal(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	var got []state.OperationStatus
	for _, op := range journal.Operations {
		got = append(got, op.Status)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("journal states %v, want %v", got, want)
	}
	return journal
}

func allowStep(ctx context.Context, _ int) error { return ctx.Err() }
