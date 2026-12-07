package mixedlab

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

// TestMixedScopedApply uses the actual Linux and gNMI drivers. A separate
// test guest supplies both clients and an out-of-band management link.
func TestMixedScopedApply(t *testing.T) {
	if os.Getenv("NETSTATE_MIXED_APPLY_LAB") != "1" {
		t.Skip("run inside the isolated mixed-platform lab")
	}
	ctx := t.Context()
	lab := openMixedLab(t)
	if err := lab.checkManagement(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(ctx, filepath.Join(t.TempDir(), "state"), lab.desired.ID.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	keys := func(context.Context, intent.Name) ([32]byte, error) { return key, nil }
	defer clear(key[:])
	before, baseline := lab.capture(t, store, keys, true)
	startTraffic := lab.traffic(t, false)
	diff, err := planner.DiffScoped(ctx, store, keys, planner.DiffRequest{Desired: lab.desired, SnapshotIDs: before})
	if err != nil || len(diff.Changes) != 2 || len(diff.Blockers) != 0 {
		t.Fatalf("expected two scoped updates: %+v, %v", diff, err)
	}
	evidence := make(map[planner.Field]planner.ChangeEvidence)
	native := make(map[planner.Field][]driver.NativeOperation)
	capabilities := make(map[planner.Field]driver.CapabilityRequest)
	for _, change := range diff.Changes {
		target := lab.targets[change.Device]
		if target == nil || change.Field != target.field || string(change.Before) != `"down"` || string(change.After) != `"up"` {
			t.Fatalf("unexpected change: %+v", change)
		}
		if err := lab.checkManagement(ctx); err != nil {
			t.Fatal(err)
		}
		evidence[change.Field] = planner.ChangeEvidence{ManagementImpact: planner.ManagementPathUnaffected}
		from := driver.ObservedField{Resource: change.Resource, Field: change.Name, State: intent.ObservationPresent, Value: change.Before}
		to := from
		to.Value = change.After
		request := driver.PlanRequest{Target: target.writer.Target(), Resource: change.Resource, Change: change.Kind,
			Before: []driver.ObservedField{from}, After: []driver.ObservedField{to}}
		operations, err := target.writer.Plan(ctx, request)
		if err != nil || len(operations) != 1 {
			t.Fatalf("native operation for %s: %v", change.Device.Name, err)
		}
		request.Before, request.After = request.After, request.Before
		if _, err := target.writer.Plan(ctx, request); err != nil {
			t.Fatalf("no inverse for %s: %v", change.Device.Name, err)
		}
		native[change.Field] = operations
		capabilities[change.Field] = target.writer.Target().Capability
	}
	schedule, err := planner.ScheduleChanges(planner.ScheduleRequest{Diff: diff, Evidence: evidence})
	if err != nil || len(schedule.Blockers) != 0 {
		t.Fatalf("scoped schedule: %+v, %v", schedule, err)
	}
	inputs := planner.PlanInputs{Desired: lab.desired, EngineDigest: sha256.Sum256([]byte("mixed lab engine")),
		PolicyDigest: sha256.Sum256([]byte("mixed lab isolated transit-only policy")), Targets: lab.planTargets(t, store, before)}
	now := time.Now().UTC()
	planKey := planner.PlanKey(key)
	artifact, err := planner.NewExecutionArtifact(planKey, planner.PlanRequest{Inputs: inputs, CreatedAt: now,
		ExpiresAt: now.Add(2 * time.Minute), Schedule: schedule, Native: native}, capabilities)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := preflight.New(lab.registry, lab, lab, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := gate.Approve(ctx, artifact, preflight.ApprovalRequest{Actor: mixedOperator,
		ConfirmedPlanID: artifact.ID(), ExpiresAt: now.Add(2 * time.Minute), AllowHighRisk: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, func(w *state.Write) error {
		return w.RecordPlan(state.Plan{Digest: state.Digest(artifact.ID()), CreatedAt: now})
	}); err != nil {
		t.Fatal(err)
	}
	runner, err := execution.New(gate, store, lab, execution.Options{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := runner.Apply(ctx, approved, preflight.Request{Actor: mixedOperator, Artifact: data, Key: planKey,
		Current: inputs, SnapshotKeys: keys, Native: native})
	if err != nil {
		t.Fatalf("approved mixed apply, run %d: %v", run, err)
	}
	journal, err := store.ExecutionJournal(ctx, run)
	if err != nil || journal.FinishedAt.IsZero() || len(journal.Operations) != 2 {
		t.Fatalf("finished mixed journal: %+v, %v", journal, err)
	}
	operations := make(map[intent.Name]state.OperationStatus)
	for _, op := range journal.Operations {
		if op.Status != state.OperationApplied || op.StartedAt.IsZero() || op.ResultAt.IsZero() {
			t.Fatalf("unconfirmed operation: %+v", op)
		}
		operations[op.Device.Name] = op.Status
	}
	if len(operations) != 2 {
		t.Fatalf("expected a write on each platform: %+v", operations)
	}
	endTraffic := lab.traffic(t, true)
	after, current := lab.capture(t, store, keys, false)
	if !reflect.DeepEqual(baseline, current) {
		t.Fatalf("unmanaged fields changed\nbefore: %+v\nafter: %+v", baseline, current)
	}
	replan, err := planner.DiffScoped(ctx, store, keys, planner.DiffRequest{Desired: lab.desired, SnapshotIDs: after})
	if err != nil || len(replan.Changes) != 0 || len(replan.Blockers) != 0 {
		t.Fatalf("second plan: %+v, %v", replan, err)
	}
	writeMixedEvidence(t, filepath.Join(lab.directory, "mixed-apply-result.json"), mixedEvidence{
		InitialChanges: len(diff.Changes), Journal: operations, UnmanagedFieldsPreserved: len(current),
		Before: startTraffic, After: endTraffic, RemainingChanges: len(replan.Changes), RemainingBlockers: len(replan.Blockers),
	})
}
