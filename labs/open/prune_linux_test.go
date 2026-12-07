package openlab

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

const (
	pruneOperator = "routing-lab-operator"
	socketDir     = "/run/frr/router-a"
	reference     = "ip route 198.18.34.0/24 198.51.102.2"
)

var (
	prunePrefix  = netip.MustParsePrefix("198.51.102.0/24")
	retiredLine  = "ip route 198.51.102.0/24 203.0.113.2 transit"
	retainedLine = "ip route 198.51.100.0/24 203.0.113.2 transit"
	pruneFields  = []intent.ManagedField{"destination", "egress", "nextHop", "routingContext"}
)

// These capability adapters qualify this exact lab boundary. The installed
// driver continues to offer its existing scoped capabilities.
type pruneDriver struct {
	linuxfrr.Driver
	driver.Executor
	read, write driver.CapabilityRequest
}

func (d pruneDriver) Capabilities() driver.Capabilities {
	caps := d.Driver.Capabilities()
	for _, profile := range []driver.CapabilityRequest{d.read, d.write} {
		caps.Entries = append(caps.Entries, driver.Capability{CapabilityRequest: profile,
			Evidence: driver.EvidenceLab, EvidenceRef: "labs/open/README.md"})
	}
	return caps
}

func (d pruneDriver) Observe(ctx context.Context, req driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
	if req.Target.Capability == d.read {
		req.Target.Capability.Mode = intent.ModeScoped
	}
	return d.Driver.Observe(ctx, req, reader)
}

type pruneLab struct {
	opener      *linuxfrr.LocalStaticRouteOpener
	writer      *linuxfrr.LocalStaticRouteWriter
	discovery   *discovery.Service
	store       *state.Store
	scope       intent.ManagedResourceFields
	field       planner.Field
	read, write driver.Target
	fingerprint string
	operation   driver.NativeOperation
	recovery    driver.NativeOperation
}

func (l *pruneLab) OpenReadOnly(ctx context.Context, target driver.Target) (discovery.ReadSession, error) {
	if target != l.read {
		return nil, discovery.ErrDenied
	}
	return l.opener.OpenReadOnly(ctx, l.opener.Target())
}

func (l *pruneLab) Discover(ctx context.Context, req driver.ObservationRequest) (driver.Observation, error) {
	return l.discovery.Discover(ctx, req)
}

func (l *pruneLab) Authorize(ctx context.Context, req preflight.Authorization) error {
	if req.Field != l.field || req.Kind != driver.ChangeDelete || req.Capability != l.write.Capability ||
		req.Actor != pruneOperator || req.ApprovedBy != pruneOperator ||
		(req.Action != preflight.ApproveAction && req.Action != preflight.ApplyAction) {
		return preflight.ErrAuthorization
	}
	// The driver deletes the entire route atomically. Ownership of the
	// destination alone cannot authorize pruning any of the other fields.
	for _, field := range l.scope.Fields {
		if _, err := l.store.Ownership(ctx, l.scope.Device, l.scope.Resource, field); err != nil {
			return errors.Join(preflight.ErrAuthorization, err)
		}
	}
	return ctx.Err()
}

func (l *pruneLab) CheckWrite(ctx context.Context, req preflight.WriteCheck) (preflight.WriteEvidence, error) {
	if req.Target != l.write || req.Field != l.field || req.Fingerprint != l.fingerprint {
		return preflight.WriteEvidence{}, preflight.ErrIdentity
	}
	proof := preflight.WriteEvidence{Target: req.Target, Fingerprint: req.Fingerprint}
	routes, err := nativeRoutes(ctx)
	if err != nil || len(routes) != 2 || !slices.Contains(routes, retiredLine) || !slices.Contains(routes, retainedLine) {
		// The isolated router must have the two known routes only. A route
		// with a recursive next hop or any unexpected route invalidates this proof.
		return proof, nil
	}
	peer := netip.MustParseAddr("198.18.1.1")
	route, err := exec.CommandContext(ctx, "ip", "-4", "-j", "route", "get", peer.String()).Output()
	var lookup []struct {
		Device string `json:"dev"`
	}
	if err == nil && json.Unmarshal(route, &lookup) == nil && len(lookup) == 1 && lookup[0].Device == "mgmt" &&
		!prunePrefix.Contains(peer) && exec.CommandContext(ctx, "ping", "-4", "-n", "-c", "1", "-W", "1", peer.String()).Run() == nil {
		proof.ManagementImpact = planner.ManagementPathUnaffected
		proof.ReferencesChecked = true
		proof.RecoveryReady = len(l.recovery.Payload) != 0
	}
	return proof, nil
}

func (l *pruneLab) CheckStep(ctx context.Context, step driver.WritePrecondition) error {
	proof, err := l.CheckWrite(ctx, preflight.WriteCheck{Target: step.Request.Target, Field: l.field, Fingerprint: step.Fingerprint})
	if err != nil || proof.ManagementImpact != planner.ManagementPathUnaffected || !proof.ReferencesChecked || !proof.RecoveryReady ||
		step.Field != l.field.Name || step.Request.Operation.Resource != l.scope.Resource {
		return preflight.ErrUnsafe
	}
	return nil
}

func (l *pruneLab) Execute(ctx context.Context, req driver.OperationRequest) (driver.MutationResult, error) {
	if req.Target != l.write || req.Operation.Kind != l.operation.Kind || req.Operation.Resource != l.scope.Resource ||
		!bytes.Equal(req.Operation.Payload, l.operation.Payload) {
		return driver.MutationResult{Outcome: driver.OutcomeNotApplied}, preflight.ErrAuthorization
	}
	req.Target = l.writer.Target()
	return l.writer.Execute(ctx, req)
}

func nativeRoutes(ctx context.Context) ([]string, error) {
	config, err := exec.CommandContext(ctx, "vtysh", "--vty_socket", socketDir, "-c", "show running-config").Output()
	if err != nil {
		return nil, err
	}
	var routes []string
	for line := range strings.SplitSeq(string(config), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "ip route ") {
			routes = append(routes, strings.TrimSpace(line))
		}
	}
	return routes, nil
}

func TestBoundedRoutePrune(t *testing.T) {
	outer := os.Getenv("NETSTATE_FRR_PRUNE_OUTER_NET")
	if outer == "" {
		t.Skip("run in the isolated open lab")
	}
	namespace, err := os.Readlink("/proc/thread-self/ns/net")
	current, readErr := os.Stat("/proc/thread-self/ns/net")
	router, statErr := os.Stat("/run/netns/router-a")
	if err != nil || readErr != nil || statErr != nil || namespace == outer || !os.SameFile(current, router) {
		t.Fatal("run inside the isolated router-a namespace")
	}
	ctx := t.Context()
	lab, desired, registry := newPruneLab(t)
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	defer clear(key[:])
	keys := func(context.Context, intent.Name) ([32]byte, error) { return key, nil }
	observation := lab.observe(t, lab.scope)
	baseline, err := lab.store.SaveDiscoveredObservation(ctx, observation, keys)
	if err != nil {
		t.Fatal(err)
	}
	lab.verifyIncompleteBoundary(t, registry, desired, keys)
	diffRequest := planner.DiffRequest{Desired: desired, SnapshotIDs: []int64{baseline}}
	diff, err := planner.DiffAuthoritative(ctx, registry, lab.store, keys, diffRequest)
	if err != nil || len(diff.Blockers) != 0 || len(diff.Changes) != len(pruneFields) {
		t.Fatalf("complete boundary diff: %+v, %v", diff, err)
	}
	var destination planner.Change
	for _, change := range diff.Changes {
		if change.Resource != lab.scope.Resource || change.Kind != driver.ChangeDelete {
			t.Fatalf("unexpected prune: %+v", change)
		}
		if change.Field == lab.field {
			destination = change
		}
	}
	absent := make([]driver.ObservedField, len(lab.scope.Fields))
	for i, field := range lab.scope.Fields {
		absent[i] = driver.ObservedField{Resource: lab.scope.Resource, Field: field, State: intent.ObservationAbsent}
	}
	lab.operation = lab.routeOperation(t, driver.ChangeDelete, observation.Fields, absent)
	lab.recovery = lab.routeOperation(t, driver.ChangeCreate, absent, observation.Fields)
	// Schedule a single native deletion under the destination field. The plan
	// still binds and rereads all four fields in the authoritative boundary.
	artifact, request, gate, runner := lab.plan(t, registry, desired, destination, baseline, planner.PlanKey(key), keys)
	review, err := artifact.Review()
	if err != nil {
		t.Fatal(err)
	}
	approve := preflight.ApprovalRequest{Actor: pruneOperator, ConfirmedPlanID: artifact.ID(),
		ExpiresAt: review.ExpiresAt, AllowHighRisk: true}
	if _, err := gate.Approve(ctx, artifact, approve); !errors.Is(err, preflight.ErrAuthorization) {
		t.Fatalf("unowned prune approval: %v", err)
	}
	t.Log("Approval refused without ownership.")
	adoption, err := lab.store.ProposeAdoption(ctx, baseline, []intent.ManagedResourceFields{lab.scope}, keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := lab.store.Adopt(ctx, adoption, state.AdoptionApproval{PlanDigest: adoption.Digest, ApprovedBy: pruneOperator,
		ApprovedAt: time.Now().UTC()}, keys); err != nil {
		t.Fatal(err)
	}
	verified, err := planner.DiffAuthoritative(ctx, registry, lab.store, keys, diffRequest)
	if err != nil || !slices.EqualFunc(diff.Changes, verified.Changes, samePruneChange) || len(verified.Blockers) != 0 {
		t.Fatalf("adopted boundary diff: %+v, %v", verified, err)
	}

	approved, err := gate.Approve(ctx, artifact, approve)
	if err != nil {
		t.Fatal(err)
	}

	setReference := func(command string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, "vtysh", "--vty_socket", socketDir, "-c", "configure terminal", "-c", command).CombinedOutput(); err != nil {
			t.Fatalf("configure dependency fixture: %v: %s", err, out)
		}
	}
	setReference(reference)
	lab.expectRefusal(t, runner, approved, request, preflight.ErrUnsafe)
	routes, err := nativeRoutes(ctx)
	if err != nil || !slices.Contains(routes, reference) {
		t.Fatalf("dependent route not installed in running configuration: %v", err)
	}
	setReference("no " + reference)

	run, err := runner.Apply(ctx, approved, request)
	if err != nil {
		t.Fatalf("approved route prune: %v", err)
	}
	journal, err := lab.store.ExecutionJournal(ctx, run)
	if err != nil || journal.FinishedAt.IsZero() || len(journal.Operations) != 1 ||
		journal.Operations[0].Resource != lab.scope.Resource || journal.Operations[0].Status != state.OperationApplied {
		t.Fatalf("prune journal: %+v, %v", journal, err)
	}
	routes, err = nativeRoutes(ctx)
	if err != nil || !slices.Equal(routes, []string{retainedLine}) {
		t.Fatalf("independent FRRouting readback: %v, %v", routes, err)
	}
	after := lab.observe(t, lab.scope)
	for _, field := range after.Fields {
		if field.State != intent.ObservationAbsent {
			t.Fatalf("expected confirmed absence: %+v", field)
		}
	}
	id, err := lab.store.SaveDiscoveredObservation(ctx, after, keys)
	if err != nil {
		t.Fatal(err)
	}
	diffRequest.SnapshotIDs = []int64{id}
	replan, err := planner.DiffAuthoritative(ctx, registry, lab.store, keys, diffRequest)
	if err != nil || len(replan.Changes) != 0 || len(replan.Blockers) != 0 {
		t.Fatalf("post-prune plan: %+v, %v", replan, err)
	}
	t.Logf("Applied one exact prune of %s. FRRouting retained %s. Fresh plan: 0 changes, 0 blockers.", prunePrefix, routes[0])
}

func samePruneChange(a, b planner.Change) bool {
	return a.Field == b.Field && a.Kind == b.Kind && bytes.Equal(a.Before, b.Before) && bytes.Equal(a.After, b.After)
}

func newPruneLab(t *testing.T) (*pruneLab, intent.CanonicalWorkspace, driver.Registry) {
	t.Helper()
	id := func(kind intent.Kind, name intent.Name) intent.ResourceID {
		return intent.ResourceID{Workspace: "open-lab", ResourceRef: intent.ResourceRef{Kind: kind, Name: name}}
	}
	device := intent.CanonicalDevice{ID: id(intent.DeviceKind, "router-a"), Driver: linuxfrr.ID,
		Interfaces: []intent.InterfaceBinding{{Name: "transit", Native: "transit"}}}
	resource := id(intent.StaticRouteKind, "retired-route")
	fingerprint, err := linuxfrr.NamespaceFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := exec.LookPath("mgmtd")
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Lookup("frr")
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	opener, err := linuxfrr.NewLocalStaticRouteOpener(linuxfrr.LocalFRRTarget{
		Device: device, Fingerprint: fingerprint, SocketDirectory: socketDir, DaemonDirectory: filepath.Dir(daemon),
		DaemonUID: uint32(uid), Prefixes: map[intent.ResourceID]netip.Prefix{resource: prunePrefix},
	})
	if err != nil {
		t.Fatal(err)
	}
	writer, err := linuxfrr.NewLocalStaticRouteWriter(opener, []intent.ResourceID{resource})
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(t.Context(), filepath.Join(t.TempDir(), "state"), device.ID.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	scope := intent.ManagedResourceFields{Device: device.ID, Resource: resource, Fields: pruneFields}
	lab := &pruneLab{opener: opener, writer: writer, store: store, scope: scope, fingerprint: fingerprint,
		read: opener.Target(), write: writer.Target(), field: planner.Field{Device: device.ID, Resource: resource, Name: "destination"}}
	lab.read.Capability.Mode, lab.write.Capability.Mode = intent.ModeAuthoritative, intent.ModeAuthoritative
	registry, err := driver.NewRegistry(pruneDriver{Executor: lab, read: lab.read.Capability, write: lab.write.Capability})
	if err != nil {
		t.Fatal(err)
	}
	lab.discovery, err = discovery.New(registry, []intent.CanonicalDevice{device}, []discovery.Enrollment{{
		Target: lab.read, Fingerprint: fingerprint, Scope: []intent.ManagedResourceFields{scope},
	}}, lab, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	desired := intent.CanonicalWorkspace{APIVersion: intent.V1Alpha1, ID: id(intent.WorkspaceKind, "open-lab"), Devices: []intent.CanonicalDevice{device},
		Management: intent.CanonicalManagement{Mode: intent.ModeAuthoritative, Deletion: intent.DeletionPrune,
			Boundaries: []intent.ManagedResourceFields{scope}}}
	return lab, desired, registry
}

func (l *pruneLab) observe(t *testing.T, scope intent.ManagedResourceFields) driver.Observation {
	t.Helper()
	result, err := l.Discover(t.Context(), driver.ObservationRequest{Target: l.read, Scope: []intent.ManagedResourceFields{scope}})
	if err != nil || !result.Complete || len(result.Fields) != len(scope.Fields) {
		t.Fatalf("FRRouting observation: %+v, %v", result, err)
	}
	return result
}

func (l *pruneLab) verifyIncompleteBoundary(t *testing.T, registry driver.Registry, desired intent.CanonicalWorkspace, keys state.SnapshotKeyProvider) {
	t.Helper()
	partial := l.scope
	partial.Fields = []intent.ManagedField{"destination"}
	id, err := l.store.SaveDiscoveredObservation(t.Context(), l.observe(t, partial), keys)
	if err != nil {
		t.Fatal(err)
	}
	diff, err := planner.DiffAuthoritative(t.Context(), registry, l.store, keys, planner.DiffRequest{Desired: desired, SnapshotIDs: []int64{id}})
	if err != nil || len(diff.Changes) != 0 || len(diff.Blockers) != len(l.scope.Fields)-1 {
		t.Fatalf("partial boundary must block prune: %+v, %v", diff, err)
	}
	for _, blocker := range diff.Blockers {
		if blocker.Code != planner.ObservationUnknown {
			t.Fatalf("unexpected blocker: %+v", blocker)
		}
	}
	t.Log("Planning refused with three missing boundary fields.")
}

func (l *pruneLab) routeOperation(t *testing.T, kind driver.ChangeKind, before, after []driver.ObservedField) driver.NativeOperation {
	t.Helper()
	ops, err := l.writer.Plan(t.Context(), driver.PlanRequest{
		Target: l.writer.Target(), Resource: l.scope.Resource, Change: kind, Before: before, After: after})
	if err != nil || len(ops) != 1 {
		t.Fatalf("expected one route operation for %s: %v", kind, err)
	}
	return ops[0]
}

func (l *pruneLab) plan(t *testing.T, registry driver.Registry, desired intent.CanonicalWorkspace, change planner.Change, id int64,
	key planner.PlanKey, keys state.SnapshotKeyProvider) (planner.PlanArtifact, preflight.Request, *preflight.Gate, *execution.Runner) {
	t.Helper()
	schedule, err := planner.ScheduleChanges(planner.ScheduleRequest{
		Diff:     planner.DiffResult{Changes: []planner.Change{change}},
		Evidence: map[planner.Field]planner.ChangeEvidence{l.field: {ManagementImpact: planner.ManagementPathUnaffected}},
	})
	if err != nil || len(schedule.Blockers) != 0 || len(schedule.Changes) != 1 {
		t.Fatalf("prune schedule: %+v, %v", schedule, err)
	}
	snapshot, err := l.store.Snapshot(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := json.Marshal(l.write.Capability)
	if err != nil {
		t.Fatal(err)
	}
	inputs := planner.PlanInputs{Desired: desired, EngineDigest: sha256.Sum256([]byte("open routing lab")),
		PolicyDigest: sha256.Sum256([]byte("exact lab route prune")), Targets: []planner.PlanTarget{{
			Device: l.scope.Device, Driver: linuxfrr.ID, DriverDigest: sha256.Sum256([]byte(linuxfrr.ID)),
			CapabilityDigest: sha256.Sum256(profile), Snapshots: []planner.PlanSnapshot{planner.SnapshotBinding(id, snapshot)},
		}}}
	native := map[planner.Field][]driver.NativeOperation{l.field: {l.operation}}
	now := time.Now().UTC()
	artifact, err := planner.NewExecutionArtifact(key, planner.PlanRequest{Inputs: inputs, CreatedAt: now, ExpiresAt: now.Add(time.Minute),
		Schedule: schedule, Native: native}, map[planner.Field]driver.CapabilityRequest{l.field: l.write.Capability})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.store.Update(t.Context(), func(w *state.Write) error {
		return w.RecordPlan(state.Plan{Digest: state.Digest(artifact.ID()), CreatedAt: now})
	}); err != nil {
		t.Fatal(err)
	}
	gate, err := preflight.New(registry, l, l, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := execution.New(gate, l.store, l, execution.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return artifact, preflight.Request{Actor: pruneOperator, Artifact: data, Key: key, Current: inputs, SnapshotKeys: keys, Native: native}, gate, runner
}

func (l *pruneLab) expectRefusal(t *testing.T, runner *execution.Runner, approved preflight.Approval, request preflight.Request, want error) {
	t.Helper()
	run, err := runner.Apply(t.Context(), approved, request)
	if !errors.Is(err, want) {
		t.Fatalf("expected refusal %v, got %v", want, err)
	}
	journal, err := l.store.ExecutionJournal(t.Context(), run)
	if err != nil || journal.FinishedAt.IsZero() || len(journal.Operations) != 0 {
		t.Fatalf("refused prune wrote to the operation journal: %+v, %v", journal, err)
	}
	t.Log("Prune refused with a dependent route present. No operations dispatched.")
}
