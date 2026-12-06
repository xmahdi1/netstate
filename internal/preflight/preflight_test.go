package preflight

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

type testDriver struct {
	capabilities driver.Capabilities
	calls        int
}

func (d *testDriver) ID() intent.DriverRef              { return "fixture.preflight" }
func (d *testDriver) Capabilities() driver.Capabilities { return d.capabilities }
func (d *testDriver) Observe(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error) {
	return driver.Observation{}, errors.New("fixture verification uses its own observation")
}
func (d *testDriver) Execute(context.Context, driver.OperationRequest) (driver.MutationResult, error) {
	d.calls++
	return driver.MutationResult{}, errors.New("preflight must not execute a change")
}

type testStore struct {
	snapshot    state.Snapshot
	observation driver.Observation
}

func (s *testStore) Snapshot(_ context.Context, id int64) (state.Snapshot, error) {
	if id != 7 {
		return state.Snapshot{}, state.ErrNotFound
	}
	return s.snapshot, nil
}

func (s *testStore) Observation(_ context.Context, id int64, _ state.SnapshotKeyProvider) (driver.Observation, error) {
	if id != 7 {
		return driver.Observation{}, state.ErrNotFound
	}
	return s.observation, nil
}

type testVerifier struct {
	fresh       driver.Observation
	evidence    WriteEvidence
	readChecks  int
	writeChecks int
	afterWrite  func()
}

func (v *testVerifier) Discover(_ context.Context, request driver.ObservationRequest) (driver.Observation, error) {
	v.readChecks++
	if len(request.Scope) != 1 || !slices.Equal(request.Scope[0].Fields, []intent.ManagedField{"mtu"}) ||
		request.Target.Capability.Operation != driver.OperationDiscover {
		return driver.Observation{}, errors.New("unexpected read scope")
	}
	return v.fresh, nil
}

func (v *testVerifier) CheckWrite(_ context.Context, check WriteCheck) (WriteEvidence, error) {
	v.writeChecks++
	if v.afterWrite != nil {
		v.afterWrite()
	}
	if check.Field.Name != "mtu" || check.Target.Capability.Operation != driver.OperationApply || check.Risk != planner.RiskHigh {
		return WriteEvidence{}, errors.New("unexpected write scope")
	}
	return v.evidence, nil
}

type testAuthorizer func(Authorization) error

func (a testAuthorizer) Authorize(_ context.Context, request Authorization) error {
	return a(request)
}

type testCase struct {
	gate     *Gate
	driver   *testDriver
	verifier *testVerifier
	store    *testStore
	field    planner.Field
	now      time.Time
	key      planner.PlanKey
	plan     planner.PlanRequest
	apply    map[planner.Field]driver.CapabilityRequest
	artifact planner.PlanArtifact
	approve  ApprovalRequest
	request  Request
}

func fixture(t *testing.T) *testCase {
	t.Helper()
	f := &testCase{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	device := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}}
	port := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "uplink"}}
	f.field = planner.Field{Device: device, Resource: port, Name: "mtu"}
	read := driver.CapabilityRequest{Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-verified",
		Feature: driver.FeatureInterface, Operation: driver.OperationDiscover, Mode: intent.ModeScoped}
	apply := read
	apply.Operation = driver.OperationApply
	profile := func(request driver.CapabilityRequest) driver.Capability {
		return driver.Capability{CapabilityRequest: request, Evidence: driver.EvidenceLab, EvidenceRef: "isolated fixture"}
	}
	f.driver = &testDriver{capabilities: driver.Capabilities{Entries: []driver.Capability{profile(read), profile(apply)}}}
	registry, err := driver.NewRegistry(f.driver)
	if err != nil {
		t.Fatal(err)
	}
	scope := intent.ManagedResourceFields{Device: device, Resource: port, Fields: []intent.ManagedField{"mtu"}}
	binding := intent.InterfaceBinding{Name: "uplink", Native: "eth0"}
	endpoint := intent.CanonicalEndpoint{Device: device, Interface: binding}
	desired := intent.CanonicalWorkspace{
		APIVersion: intent.V1Alpha1, ID: intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.WorkspaceKind, Name: "lab"}},
		Devices:    []intent.CanonicalDevice{{ID: device, Driver: f.driver.ID(), Interfaces: []intent.InterfaceBinding{binding}}},
		Interfaces: []intent.CanonicalInterface{{Target: endpoint, MTU: 1500}},
		Management: intent.CanonicalManagement{Mode: intent.ModeScoped, Deletion: intent.DeletionPreserve, Ownership: []intent.ManagedResourceFields{scope}},
	}
	change := planner.Change{Field: f.field, Kind: driver.ChangeUpdate, Before: json.RawMessage("1400"), After: json.RawMessage("1500")}
	schedule, err := planner.ScheduleChanges(planner.ScheduleRequest{
		Diff: planner.DiffResult{Changes: []planner.Change{change}},
		Evidence: map[planner.Field]planner.ChangeEvidence{
			f.field: {ManagementImpact: planner.ManagementPathUnaffected, ReferencesChecked: true},
		},
	})
	if err != nil || len(schedule.Changes) != 1 {
		t.Fatalf("schedule = %+v, %v", schedule, err)
	}

	snapshot := state.Snapshot{Device: device, Digest: state.Digest(sha256.Sum256([]byte("encrypted fixture"))), CapturedAt: f.now.Add(-2 * time.Minute)}
	f.store = &testStore{snapshot: snapshot, observation: driver.Observation{
		Device: device, Fingerprint: "enrolled-fixture", ObservedAt: snapshot.CapturedAt, Capability: read, Complete: true,
		Fields: []driver.ObservedField{{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: json.RawMessage("1400")}},
	}}
	f.verifier = &testVerifier{fresh: f.store.observation, evidence: WriteEvidence{
		Target: driver.Target{Device: device, Capability: apply}, Fingerprint: f.store.observation.Fingerprint,
		ManagementImpact: planner.ManagementPathUnaffected, RecoveryReady: true,
	}}
	f.verifier.fresh.Fields = slices.Clone(f.store.observation.Fields)
	f.verifier.fresh.ObservedAt = f.now
	f.gate, err = New(registry, testAuthorizer(func(request Authorization) error {
		if request.Field != f.field || request.Kind != driver.ChangeUpdate || request.Capability != apply ||
			request.PlanID != f.artifact.ID() || request.Policy != f.plan.Inputs.PolicyDigest ||
			(request.Action == ApproveAction && request.Actor != "reviewer") ||
			(request.Action == ApplyAction && (request.Actor != "operator" || request.ApprovedBy != "reviewer")) {
			return errors.New("scope denied")
		}
		return nil
	}), f.verifier, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.gate.now = func() time.Time { return f.now }
	f.key = planner.PlanKey(sha256.Sum256([]byte("execution fixture key")))
	inputs := planner.PlanInputs{Desired: desired, EngineDigest: testDigest("engine"), PolicyDigest: testDigest("policy"),
		Targets: []planner.PlanTarget{{
			Device: device, Driver: f.driver.ID(), DriverDigest: testDigest("driver"), CapabilityDigest: testDigest("capabilities"),
			Snapshots: []planner.PlanSnapshot{planner.SnapshotBinding(7, snapshot)},
		}}}
	native := map[planner.Field][]driver.NativeOperation{
		f.field: {{Resource: port, Kind: "set-mtu", Payload: json.RawMessage(`{"mtu":1500}`), Preview: "fixture display only"}},
	}
	f.plan = planner.PlanRequest{Inputs: inputs, CreatedAt: f.now.Add(-time.Minute), ExpiresAt: f.now.Add(5 * time.Minute), Schedule: schedule, Native: native}
	f.apply = map[planner.Field]driver.CapabilityRequest{f.field: apply}
	f.artifact, err = planner.NewExecutionArtifact(f.key, f.plan, f.apply)
	if err != nil {
		t.Fatal(err)
	}
	f.approve = ApprovalRequest{Actor: "reviewer", ConfirmedPlanID: f.artifact.ID(), ExpiresAt: f.now.Add(time.Minute), AllowHighRisk: true}
	f.request = Request{Actor: "operator", Artifact: artifactJSON(t, f.artifact), Current: inputs, Key: f.key,
		Store: f.store, SnapshotKeys: func(context.Context, intent.Name) ([32]byte, error) {
			return sha256.Sum256([]byte("observation fixture key")), nil
		}, Native: native}
	return f
}

func TestAuthoritativePreflightRequiresWholeBoundary(t *testing.T) {
	f := fixture(t)
	f.plan.Inputs.Desired.Management = intent.CanonicalManagement{
		Mode: intent.ModeAuthoritative, Deletion: intent.DeletionPrune,
		Boundaries: []intent.ManagedResourceFields{{Device: f.field.Device, Resource: f.field.Resource, Fields: []intent.ManagedField{"mtu", "description"}}},
	}
	apply := f.apply[f.field]
	apply.Mode = intent.ModeAuthoritative
	f.apply[f.field] = apply
	for i := range f.driver.capabilities.Entries {
		f.driver.capabilities.Entries[i].Mode = intent.ModeAuthoritative
	}
	f.store.observation.Capability.Mode = intent.ModeAuthoritative
	f.gate.authorizer = testAuthorizer(func(Authorization) error { return nil })
	artifact, err := planner.NewExecutionArtifact(f.key, f.plan, f.apply)
	if err != nil {
		t.Fatal(err)
	}
	f.artifact, f.approve.ConfirmedPlanID = artifact, artifact.ID()
	f.request.Artifact, f.request.Current = artifactJSON(t, artifact), f.plan.Inputs
	prepared, err := f.gate.Check(t.Context(), f.approval(t), f.request)
	if prepared.PlanID() != (planner.PlanDigest{}) || !errors.Is(err, ErrObservation) || f.verifier.readChecks != 0 {
		t.Fatalf("incomplete authority boundary reached device checks: %+v, %v", prepared, err)
	}
}

func testDigest(label string) planner.PlanDigest {
	return planner.PlanDigest(sha256.Sum256([]byte(label)))
}

func artifactJSON(t *testing.T, artifact planner.PlanArtifact) []byte {
	t.Helper()
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (f *testCase) approval(t *testing.T) Approval {
	t.Helper()
	approved, err := f.gate.Approve(t.Context(), f.artifact, f.approve)
	if err != nil {
		t.Fatal(err)
	}
	return approved
}

func TestPreflightChecksApprovedPlanAndReturnsOnlyBoundOperations(t *testing.T) {
	f := fixture(t)
	prepared, err := f.gate.Check(t.Context(), f.approval(t), f.request)
	if err != nil || prepared.PlanID() != f.artifact.ID() || !prepared.ValidUntil().Equal(f.approve.ExpiresAt) {
		t.Fatalf("preflight failed: %v", err)
	}
	operations, err := prepared.Operations(f.now)
	if err != nil || len(operations) != 1 || operations[0].Target != f.verifier.evidence.Target ||
		string(operations[0].Operation.Payload) != `{"mtu":1500}` || operations[0].Operation.Preview != "" {
		t.Fatalf("unexpected operations: %+v, %v", operations, err)
	}
	steps, err := prepared.Schedule(f.now)
	if err != nil || len(steps) != 1 || steps[0].Digest == (planner.PlanDigest{}) ||
		steps[0].Fingerprint != f.verifier.fresh.Fingerprint || string(steps[0].Baseline) != "1400" {
		t.Fatalf("unexpected schedule: %+v, %v", steps, err)
	}
	steps[0].Baseline[0] = '!'
	again, err := prepared.Schedule(f.now)
	if err != nil || string(again[0].Baseline) != "1400" {
		t.Fatalf("prepared baseline was mutable: %+v, %v", again, err)
	}
	f.request.Native[f.field][0].Payload[0] = '!'
	operations[0].Operation.Payload[0] = '!'
	operations, err = prepared.Operations(f.now)
	if err != nil || string(operations[0].Operation.Payload) != `{"mtu":1500}` {
		t.Fatalf("prepared payload was mutable: %+v, %v", operations, err)
	}
	if _, err := prepared.Operations(f.approve.ExpiresAt); !errors.Is(err, ErrApproval) {
		t.Fatalf("expired authorization returned %v", err)
	}
	if f.driver.calls != 0 || f.verifier.readChecks != 1 || f.verifier.writeChecks != 1 {
		t.Fatal("expected read-only checks and no execution")
	}
}

func TestCheckedScheduleKeepsNativeOrderAndReviewedDependencies(t *testing.T) {
	f := fixture(t)
	want := f.plan.Native[f.field][0]
	f.plan.Native[f.field] = append(f.plan.Native[f.field], want)
	other := f.field
	other.Name = "description"
	f.plan.Inputs.Desired.Management.Ownership[0].Fields = []intent.ManagedField{"description", "mtu"}
	first := f.plan.Schedule.Changes[0]
	second := planner.ScheduledChange{
		Change:    planner.Change{Field: other, Kind: driver.ChangeUpdate, Before: json.RawMessage(`"prior"`), After: json.RawMessage(`"desired"`)},
		DependsOn: []planner.Field{first.Field}, Risk: planner.RiskLow, RiskReason: planner.DescriptionOnly,
	}
	f.plan.Schedule.Changes = append(f.plan.Schedule.Changes, second)
	f.plan.Native[other] = []driver.NativeOperation{{Resource: other.Resource, Kind: "set-description", Payload: json.RawMessage(`{"description":"desired"}`)}}
	f.apply[other] = f.apply[f.field]
	artifact, err := planner.NewExecutionArtifact(f.key, f.plan, f.apply)
	if err != nil {
		t.Fatal(err)
	}
	review, err := artifact.Review()
	if err != nil {
		t.Fatal(err)
	}
	steps, err := f.gate.checkOperations(review, f.request)
	if err != nil || len(steps) != 3 || len(steps[0].DependsOn) != 0 ||
		!slices.Equal(steps[1].DependsOn, []int{0}) || !slices.Equal(steps[2].DependsOn, []int{1}) ||
		steps[2].Field != other || steps[1].NativeIndex != 1 {
		t.Fatalf("checked schedule = %+v, %v", steps, err)
	}
}

func TestRecoveryApprovalAndDispatchUseRecoveryPolicy(t *testing.T) {
	f := fixture(t)
	source := planner.RecoveryBinding{Run: 7, Plan: f.artifact.ID()}
	recovery, err := planner.NewRecoveryArtifact(f.key, f.plan, f.apply, source)
	if err != nil {
		t.Fatal(err)
	}
	f.approve.ConfirmedPlanID = recovery.ID()
	f.request.Artifact = artifactJSON(t, recovery)
	var actions []Action
	f.gate.authorizer = testAuthorizer(func(request Authorization) error {
		if request.Recovery != source || request.PlanID != recovery.ID() {
			return errors.New("compensation does not match the reviewed source")
		}
		actions = append(actions, request.Action)
		return nil
	})
	approval, err := f.gate.Approve(t.Context(), recovery, f.approve)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := f.gate.Check(t.Context(), approval, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.AuthorizeStep(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	want := []Action{ApproveRecoveryAction, ApproveRecoveryAction, RecoverAction, ApproveRecoveryAction, RecoverAction, ApproveRecoveryAction, RecoverAction}
	if !slices.Equal(actions, want) || f.driver.calls != 0 {
		t.Fatalf("recovery actions = %v, native calls = %d", actions, f.driver.calls)
	}
}

func TestApprovalRequiresIssuedArtifactExplicitIDAndRisk(t *testing.T) {
	f := fixture(t)
	preview, err := planner.NewPlanArtifact(f.key, f.plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.gate.Approve(t.Context(), preview, f.approve); !errors.Is(err, ErrPreview) {
		t.Fatalf("preview approval returned %v", err)
	}
	opened, err := planner.OpenPlanArtifact(f.request.Artifact, f.artifact.ID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.gate.Approve(t.Context(), opened, f.approve); !errors.Is(err, ErrApproval) {
		t.Fatalf("file approval returned %v", err)
	}
	approval := f.approve
	approval.ConfirmedPlanID = testDigest("another plan")
	if _, err := f.gate.Approve(t.Context(), f.artifact, approval); !errors.Is(err, ErrApproval) {
		t.Fatalf("unconfirmed ID returned %v", err)
	}
	approval = f.approve
	approval.AllowHighRisk = false
	if _, err := f.gate.Approve(t.Context(), f.artifact, approval); !errors.Is(err, ErrApproval) {
		t.Fatalf("unapproved high risk returned %v", err)
	}
	if f.verifier.readChecks != 0 || f.verifier.writeChecks != 0 || f.driver.calls != 0 {
		t.Fatal("approval attempted device I/O")
	}
}

func TestPreflightDenialsBeforeDeviceReads(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *testCase)
		want   error
	}{
		{"tampered artifact", func(_ *testing.T, f *testCase) {
			f.request.Artifact = bytes.ReplaceAll(f.request.Artifact, []byte(`"after":1500`), []byte(`"after":1600`))
		}, planner.ErrPlanMismatch},
		{"approval for another plan", func(t *testing.T, f *testCase) {
			f.plan.ExpiresAt = f.plan.ExpiresAt.Add(time.Minute)
			other, err := planner.NewExecutionArtifact(f.key, f.plan, f.apply)
			if err != nil {
				t.Fatal(err)
			}
			f.request.Artifact = artifactJSON(t, other)
		}, planner.ErrPlanMismatch},
		{"changed policy", func(_ *testing.T, f *testCase) { f.request.Current.PolicyDigest = testDigest("changed policy") }, planner.ErrStalePlan},
		{"changed workspace", func(_ *testing.T, f *testCase) { f.request.Current.Desired.ID.Name = "other" }, planner.ErrStalePlan},
		{"expired approval", func(_ *testing.T, f *testCase) { f.now = f.approve.ExpiresAt }, ErrApproval},
		{"unauthorized operator", func(_ *testing.T, f *testCase) { f.request.Actor = "untrusted" }, ErrAuthorization},
		{"changed native payload", func(_ *testing.T, f *testCase) {
			f.request.Native[f.field][0].Payload = json.RawMessage(`{"mtu":1600}`)
		}, planner.ErrPlanMismatch},
		{"unqualified write profile", func(t *testing.T, f *testCase) {
			readOnly := &testDriver{capabilities: driver.Capabilities{Entries: f.driver.capabilities.Entries[:1]}}
			registry, err := driver.NewRegistry(readOnly)
			if err != nil {
				t.Fatal(err)
			}
			f.gate.registry = registry
		}, ErrCapability},
		{"changed snapshot checksum", func(_ *testing.T, f *testCase) { f.store.snapshot.Digest[0] ^= 1 }, ErrObservation},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := fixture(t)
			approved := f.approval(t)
			test.mutate(t, f)
			prepared, err := f.gate.Check(t.Context(), approved, f.request)
			if prepared.PlanID() != (planner.PlanDigest{}) || !errors.Is(err, test.want) ||
				f.verifier.readChecks != 0 || f.verifier.writeChecks != 0 || f.driver.calls != 0 {
				t.Fatalf("preflight = %v, reads=%d, write checks=%d", err, f.verifier.readChecks, f.verifier.writeChecks)
			}
		})
	}
}

func TestPreflightDeniesUnsafeFreshEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testCase)
		want   error
	}{
		{"changed field", func(f *testCase) { f.verifier.fresh.Fields[0].Value = json.RawMessage("1600") }, ErrObservation},
		{"unknown field", func(f *testCase) { f.verifier.fresh.Fields[0].State = intent.ObservationUnknown }, ErrObservation},
		{"cached read", func(f *testCase) { f.verifier.fresh.ObservedAt = f.now.Add(-time.Second) }, ErrObservation},
		{"wrong read identity", func(f *testCase) { f.verifier.fresh.Fingerprint = "different-peer" }, ErrIdentity},
		{"wrong write identity", func(f *testCase) { f.verifier.evidence.Fingerprint = "different-peer" }, ErrIdentity},
		{"wrong write profile", func(f *testCase) { f.verifier.evidence.Target.Capability.Transport = "other" }, ErrIdentity},
		{"unknown management path", func(f *testCase) { f.verifier.evidence.ManagementImpact = planner.ManagementImpactUnknown }, ErrUnsafe},
		{"no recovery evidence", func(f *testCase) { f.verifier.evidence.RecoveryReady = false }, ErrUnsafe},
		{"expired during verification", func(f *testCase) { f.verifier.afterWrite = func() { f.now = f.approve.ExpiresAt } }, ErrApproval},
		{"revoked during verification", func(f *testCase) {
			f.verifier.afterWrite = func() {
				f.gate.authorizer = testAuthorizer(func(Authorization) error { return errors.New("revoked") })
			}
		}, ErrAuthorization},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := fixture(t)
			approved := f.approval(t)
			test.mutate(f)
			prepared, err := f.gate.Check(t.Context(), approved, f.request)
			if prepared.PlanID() != (planner.PlanDigest{}) || !errors.Is(err, test.want) || f.driver.calls != 0 {
				t.Fatalf("preflight = %+v, %v, writes=%d", prepared, err, f.driver.calls)
			}
		})
	}
}
