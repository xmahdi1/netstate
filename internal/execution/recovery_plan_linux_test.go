package execution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

type recoveryPlannerFunc func(context.Context, driver.PlanRequest) ([]driver.NativeOperation, error)

func (f recoveryPlannerFunc) Plan(ctx context.Context, req driver.PlanRequest) ([]driver.NativeOperation, error) {
	return f(ctx, req)
}

func TestRecoveryPlanRestoresSavedValueAndRequiresSeparateApproval(t *testing.T) {
	store := fixtureStore(t)
	gate, originalApproval, original, _ := approvedFixture(t, store)
	request, field := recoveryFixture(t, store, originalApproval, original, "1500")
	ctx := t.Context()
	recovery, err := PlanRecovery(ctx, store, request)
	if err != nil {
		t.Fatal(err)
	}
	review, err := recovery.Artifact.Review()
	if err != nil || len(review.Changes) != 1 || review.Changes[0].Field != field ||
		string(review.Changes[0].Before) != "1500" || string(review.Changes[0].After) != "1400" ||
		review.Recovery == nil || review.Recovery.Run != request.SourceRun || review.Recovery.Plan != originalApproval.PlanID() ||
		recovery.Artifact.ID() == originalApproval.PlanID() || recovery.Inputs.Desired.Interfaces[0].MTU != 1400 ||
		request.Current.Desired.Interfaces[0].MTU != 1500 {
		t.Fatalf("unexpected recovery artifact: %+v, %v", review, err)
	}
	if _, err := gate.Approve(ctx, recovery.Artifact, preflight.ApprovalRequest{
		Actor: "owner", ConfirmedPlanID: originalApproval.PlanID(), ExpiresAt: request.ExpiresAt, AllowHighRisk: true,
	}); !errors.Is(err, preflight.ErrApproval) {
		t.Fatalf("the original plan ID approved compensation: %v", err)
	}
	approval, err := gate.Approve(ctx, recovery.Artifact, preflight.ApprovalRequest{
		Actor: "owner", ConfirmedPlanID: recovery.Artifact.ID(), ExpiresAt: request.ExpiresAt, AllowHighRisk: true,
	})
	if err != nil || approval.Recovery() != *review.Recovery {
		t.Fatalf("compensation approval lost the source: %v", err)
	}
	runner, err := New(gate, store, fixtureWriter{write: func(context.Context, driver.OperationRequest) (driver.MutationResult, error) {
		t.Error("ordinary apply called the recovery writer")
		return driver.MutationResult{}, errors.New("unexpected call")
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if id, err := runner.Apply(ctx, approval, original); id != 0 || !errors.Is(err, preflight.ErrApproval) {
		t.Fatalf("ordinary apply accepted recovery approval: %d, %v", id, err)
	}
}

func TestRecoveryPlanRejectsUnknownDriftAndOldObservations(t *testing.T) {
	for _, test := range []struct {
		name   string
		value  string
		mutate func(*RecoveryPlanRequest)
		want   error
	}{
		{name: "external edit", value: "1600", want: ErrManualRecovery},
		{name: "pre-execution evidence", value: "1500", mutate: func(req *RecoveryPlanRequest) {
			req.Current.Targets = req.Original.Targets
		}, want: ErrManualRecovery},
		{name: "changed driver", value: "1500", mutate: func(req *RecoveryPlanRequest) {
			req.Current.Targets[0].DriverDigest = sha256.Sum256([]byte("replacement driver"))
		}, want: ErrManualRecovery},
		{name: "missing management evidence", value: "1500", mutate: func(req *RecoveryPlanRequest) {
			req.Evidence = nil
		}, want: ErrManualRecovery},
		{name: "untrusted source inputs", value: "1500", mutate: func(req *RecoveryPlanRequest) {
			req.Original.EngineDigest = sha256.Sum256([]byte("other engine"))
		}, want: planner.ErrStalePlan},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := fixtureStore(t)
			_, approval, original, _ := approvedFixture(t, store)
			req, _ := recoveryFixture(t, store, approval, original, test.value)
			if test.mutate != nil {
				test.mutate(&req)
			}
			if _, err := PlanRecovery(t.Context(), store, req); !errors.Is(err, test.want) {
				t.Fatalf("recovery planning returned %v, want %v", err, test.want)
			}
		})
	}
}

func TestRecoverySelectionReversesOnlyCompletelyAppliedFields(t *testing.T) {
	first := fixtureStep("edge", "first").Field
	second := fixtureStep("core", "second").Field
	one, two, three := sha256.Sum256([]byte("first")), sha256.Sum256([]byte("second")), sha256.Sum256([]byte("third"))
	changes := []planner.PlanChange{
		{ScheduledChange: planner.ScheduledChange{Change: planner.Change{Field: first}},
			Native: []planner.NativeAction{{Resource: first.Resource, PayloadDigest: one}, {Resource: first.Resource, PayloadDigest: two}}},
		{ScheduledChange: planner.ScheduledChange{Change: planner.Change{Field: second}},
			Native: []planner.NativeAction{{Resource: second.Resource, PayloadDigest: three}}},
	}
	journal := []state.JournalOperation{
		{Position: 0, Status: state.OperationApplied, OperationIntent: state.OperationIntent{Digest: one, Device: first.Device, Resource: first.Resource}},
		{Position: 1, Status: state.OperationApplied, OperationIntent: state.OperationIntent{Digest: two, Device: first.Device, Resource: first.Resource}},
		{Position: 2, Status: state.OperationApplied, OperationIntent: state.OperationIntent{Digest: three, Device: second.Device, Resource: second.Resource}},
	}
	if ordered, err := appliedChanges(changes, journal); err != nil || len(ordered) != 2 || ordered[0].Field != second || ordered[1].Field != first {
		t.Fatalf("wrong compensation order: %v, %v", ordered, err)
	}
	journal[2].Status = state.OperationNotApplied
	if ordered, err := appliedChanges(changes, journal); err != nil || len(ordered) != 1 || ordered[0].Field != first {
		t.Fatalf("a rejected action was compensated: %v, %v", ordered, err)
	}
	journal[1].Status = state.OperationNotApplied
	if _, err := appliedChanges(changes, journal); !errors.Is(err, ErrManualRecovery) {
		t.Fatalf("a partly applied field was treated as safe: %v", err)
	}
	journal[1].Status = state.OperationUnknown
	if _, err := appliedChanges(changes, journal); !errors.Is(err, ErrManualRecovery) {
		t.Fatalf("an uncertain operation was treated as safe: %v", err)
	}
	journal[1].Digest = three
	if _, err := appliedChanges(changes, journal); !errors.Is(err, planner.ErrPlanMismatch) {
		t.Fatalf("mismatched journal digest returned %v", err)
	}
}

func recoveryFixture(t *testing.T, store *state.Store, approval preflight.Approval, original preflight.Request, value string) (RecoveryPlanRequest, planner.Field) {
	t.Helper()
	ctx := t.Context()
	artifact, err := planner.OpenPlanArtifact(original.Artifact, approval.PlanID())
	if err != nil {
		t.Fatal(err)
	}
	review, err := artifact.Review()
	if err != nil {
		t.Fatal(err)
	}
	change := review.Changes[0]
	run, err := store.BeginExecution(ctx, state.Digest(artifact.ID()))
	if err != nil {
		t.Fatal(err)
	}
	digest := state.Digest(change.Native[0].PayloadDigest)
	if err := run.Prepare(ctx, []state.OperationIntent{{Device: change.Device, Resource: change.Resource, Digest: digest}}); err != nil {
		t.Fatal(err)
	}
	if err := run.StartOperation(ctx, 0, digest); err != nil {
		t.Fatal(err)
	}
	if err := run.RecordOutcome(ctx, 0, state.OperationApplied); err != nil {
		t.Fatal(err)
	}
	if err := run.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	current := original.Current
	current.Targets = slices.Clone(current.Targets)
	observation, err := store.Observation(ctx, current.Targets[0].Snapshots[0].ID, original.SnapshotKeys)
	if err != nil {
		t.Fatal(err)
	}
	observation.Fields[0].Value = json.RawMessage(value)
	observation.ObservedAt = time.Now().UTC()
	id, err := store.SaveObservation(ctx, observation, original.SnapshotKeys)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	current.Targets[0].Snapshots = []planner.PlanSnapshot{planner.SnapshotBinding(id, snapshot)}
	now := time.Now().UTC()
	target := driver.Target{Device: change.Device, Capability: *change.Apply}
	return RecoveryPlanRequest{SourceRun: run.ID(), Artifact: original.Artifact, Original: original.Current,
		Current: current, Key: original.Key, SnapshotKeys: original.SnapshotKeys, CreatedAt: now, ExpiresAt: now.Add(time.Minute),
		Evidence: map[planner.Field]planner.ChangeEvidence{change.Field: {ManagementImpact: planner.ManagementPathUnaffected}},
		Planners: map[driver.Target]driver.Planner{target: recoveryPlannerFunc(func(_ context.Context, req driver.PlanRequest) ([]driver.NativeOperation, error) {
			if req.Target != target || req.Change != driver.ChangeUpdate || string(req.Before[0].Value) != "1500" || string(req.After[0].Value) != "1400" {
				return nil, errors.New("wrong inverse")
			}
			return []driver.NativeOperation{{Resource: change.Resource, Kind: "set-mtu", Payload: json.RawMessage("{\"mtu\":1400}")}}, nil
		})},
	}, change.Field
}
