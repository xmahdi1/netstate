package execution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestApplyUsesApprovedArtifactAndJournalsBeforeDispatch(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		name := "approved dispatch"
		if revoked {
			name = "revoked after preflight"
		}
		t.Run(name, func(t *testing.T) {
			store := fixtureStore(t)
			gate, approval, request, authorizer := approvedFixture(t, store)
			dispatched := 0
			writer := fixtureWriter{
				check: func(_ context.Context, step driver.WritePrecondition) error {
					if step.Fingerprint != "enrolled-fixture" || string(step.Baseline) != "1400" || step.NativeIndex != 0 {
						return errors.New("expected bound preconditions")
					}
					authorizer.denied = revoked
					step.Request.Operation.Payload[0] = '!'
					return nil
				},
				write: func(ctx context.Context, operation driver.OperationRequest) (driver.MutationResult, error) {
					dispatched++
					id, err := store.UnfinishedExecution(ctx)
					if err != nil {
						return driver.MutationResult{}, err
					}
					record, err := store.ExecutionJournal(ctx, id)
					if err != nil || len(record.Operations) != 1 || record.Operations[0].Status != state.OperationStarted ||
						string(operation.Operation.Payload) != `{"mtu":1500}` {
						return driver.MutationResult{}, errors.New("dispatch without committed start or exact payload")
					}
					return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
				},
			}
			runner, err := New(gate, store, writer, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runner.Apply(t.Context(), preflight.Approval{}, request); !errors.Is(err, preflight.ErrApproval) {
				t.Fatalf("unapproved request returned %v", err)
			}
			run, err := runner.Apply(t.Context(), approval, request)
			if revoked {
				if !errors.Is(err, preflight.ErrAuthorization) || dispatched != 0 {
					t.Fatalf("revoked authorization returned %v with %d writes", err, dispatched)
				}
				assertStatuses(t, store, run, state.OperationSkipped)
				return
			}
			if err != nil || dispatched != 1 {
				t.Fatalf("approved dispatch returned %v with %d writes", err, dispatched)
			}
			assertStatuses(t, store, run, state.OperationApplied)
		})
	}
}

func TestApplyRefusesLockContentionAndStaleInputs(t *testing.T) {
	ctx := t.Context()
	store := fixtureStore(t)
	gate, approval, request, _ := approvedFixture(t, store)
	writer := fixtureWriter{
		check: func(context.Context, driver.WritePrecondition) error {
			t.Error("blocked plan reached native preconditions")
			return preflight.ErrUnsafe
		},
		write: func(context.Context, driver.OperationRequest) (driver.MutationResult, error) {
			t.Error("blocked plan reached a write")
			return driver.MutationResult{}, preflight.ErrUnsafe
		},
	}
	runner, err := New(gate, store, writer, Options{})
	if err != nil {
		t.Fatal(err)
	}
	active, err := store.BeginExecution(ctx, state.Digest(approval.PlanID()))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := runner.Apply(ctx, approval, request); id != 0 || !errors.Is(err, state.ErrExecutionLocked) {
		t.Fatalf("competing apply: run %d, error %v", id, err)
	}
	if id, err := store.UnfinishedExecution(ctx); id != active.ID() || err != nil {
		t.Fatalf("competing apply disturbed the lock: run %d, error %v", id, err)
	}
	if err := active.Finish(ctx); err != nil {
		t.Fatal(err)
	}

	request.Current.Desired.Interfaces[0].MTU = 1600
	id, err := runner.Apply(ctx, approval, request)
	if id == 0 || !errors.Is(err, planner.ErrStalePlan) {
		t.Fatalf("changed intent: run %d, error %v", id, err)
	}
	journal, err := store.ExecutionJournal(ctx, id)
	if err != nil || journal.FinishedAt.IsZero() || journal.Prepared || len(journal.Operations) != 0 {
		t.Fatalf("stale plan journal: %+v, %v", journal, err)
	}
	if _, err := store.UnfinishedExecution(ctx); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("stale plan left the workspace locked: %v", err)
	}
}

func approvedFixture(t *testing.T, store *state.Store) (*preflight.Gate, preflight.Approval, preflight.Request, *fixtureAuthorizer) {
	t.Helper()
	now := time.Now().UTC()
	step := fixtureStep("edge", "set-mtu")
	field := step.Field
	read := driver.CapabilityRequest{Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-verified",
		Feature: driver.FeatureInterface, Operation: driver.OperationDiscover, Mode: intent.ModeScoped}
	write := read
	write.Operation = driver.OperationApply
	bound := driver.Capabilities{Entries: []driver.Capability{
		{CapabilityRequest: read, Evidence: driver.EvidenceLab, EvidenceRef: "fixture"},
		{CapabilityRequest: write, Evidence: driver.EvidenceLab, EvidenceRef: "fixture"},
	}}
	registry, err := driver.NewRegistry(fixtureDriver{capabilities: bound})
	if err != nil {
		t.Fatal(err)
	}
	observation := driver.Observation{Device: field.Device, Fingerprint: "enrolled-fixture", ObservedAt: now.Add(-time.Minute),
		Capability: read, Complete: true, Fields: []driver.ObservedField{{
			Resource: field.Resource, Field: field.Name, State: intent.ObservationPresent, Value: json.RawMessage("1400"),
		}}}
	keys := func(context.Context, intent.Name) ([32]byte, error) {
		return sha256.Sum256([]byte("fixture snapshot key")), nil
	}
	ctx := t.Context()
	id, err := store.SaveDiscoveredObservation(ctx, observation, keys)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	binding := intent.InterfaceBinding{Name: "uplink", Native: "eth0"}
	device := intent.CanonicalDevice{ID: field.Device, Driver: "fixture.driver", Interfaces: []intent.InterfaceBinding{binding}}
	inputs := planner.PlanInputs{Desired: intent.CanonicalWorkspace{
		APIVersion: intent.V1Alpha1, ID: intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.WorkspaceKind, Name: "lab"}},
		Devices: []intent.CanonicalDevice{device}, Interfaces: []intent.CanonicalInterface{{
			Target: intent.CanonicalEndpoint{Device: field.Device, Interface: binding}, MTU: 1500,
		}},
		Management: intent.CanonicalManagement{Mode: intent.ModeScoped, Deletion: intent.DeletionPreserve,
			Ownership: []intent.ManagedResourceFields{{Device: field.Device, Resource: field.Resource, Fields: []intent.ManagedField{field.Name}}}},
	}, EngineDigest: sha256.Sum256([]byte("engine")), PolicyDigest: sha256.Sum256([]byte("policy")),
		Targets: []planner.PlanTarget{{Device: field.Device, Driver: device.Driver,
			DriverDigest: sha256.Sum256([]byte("driver")), CapabilityDigest: sha256.Sum256([]byte("capability")),
			Snapshots: []planner.PlanSnapshot{planner.SnapshotBinding(id, snapshot)}}},
	}
	change := planner.Change{Field: field, Kind: driver.ChangeUpdate, Before: json.RawMessage("1400"), After: json.RawMessage("1500")}
	schedule, err := planner.ScheduleChanges(planner.ScheduleRequest{Diff: planner.DiffResult{Changes: []planner.Change{change}},
		Evidence: map[planner.Field]planner.ChangeEvidence{field: {ManagementImpact: planner.ManagementPathUnaffected}}})
	if err != nil {
		t.Fatal(err)
	}
	key := planner.PlanKey(sha256.Sum256([]byte("plan key")))
	native := map[planner.Field][]driver.NativeOperation{field: {step.Request.Operation}}
	artifact, err := planner.NewExecutionArtifact(key, planner.PlanRequest{Inputs: inputs, CreatedAt: now,
		ExpiresAt: now.Add(time.Minute), Schedule: schedule, Native: native}, map[planner.Field]driver.CapabilityRequest{field: write})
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
	authorizer := &fixtureAuthorizer{}
	gate, err := preflight.New(registry, authorizer, fixtureVerifier{observation}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := gate.Approve(ctx, artifact, preflight.ApprovalRequest{Actor: "owner", ConfirmedPlanID: artifact.ID(),
		ExpiresAt: now.Add(time.Minute), AllowHighRisk: true})
	if err != nil {
		t.Fatal(err)
	}
	return gate, approval, preflight.Request{Actor: "operator", Artifact: data, Current: inputs,
		Key: key, SnapshotKeys: keys, Native: native}, authorizer
}

type fixtureDriver struct{ capabilities driver.Capabilities }

func (d fixtureDriver) ID() intent.DriverRef              { return "fixture.driver" }
func (d fixtureDriver) Capabilities() driver.Capabilities { return d.capabilities }
func (fixtureDriver) Observe(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error) {
	return driver.Observation{}, errors.New("test evidence supplied by the verifier")
}
func (fixtureDriver) Execute(context.Context, driver.OperationRequest) (driver.MutationResult, error) {
	return driver.MutationResult{}, errors.New("tests dispatch through the bound writer")
}

type fixtureAuthorizer struct{ denied bool }

func (a *fixtureAuthorizer) Authorize(context.Context, preflight.Authorization) error {
	if a.denied {
		return errors.New("permission revoked")
	}
	return nil
}

type fixtureVerifier struct{ observation driver.Observation }

func (v fixtureVerifier) Discover(context.Context, driver.ObservationRequest) (driver.Observation, error) {
	observed := v.observation
	observed.ObservedAt = time.Now().UTC()
	return observed, nil
}

func (v fixtureVerifier) CheckWrite(_ context.Context, check preflight.WriteCheck) (preflight.WriteEvidence, error) {
	return preflight.WriteEvidence{Target: check.Target, Fingerprint: v.observation.Fingerprint,
		ManagementImpact: planner.ManagementPathUnaffected, RecoveryReady: true}, nil
}
