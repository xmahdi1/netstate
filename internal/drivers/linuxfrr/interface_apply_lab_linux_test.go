package linuxfrr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestLinuxInterfaceApplyLab(t *testing.T) {
	if os.Getenv("NETSTATE_LINUX_INTERFACE_APPLY_LAB") != "1" {
		t.Skip("set NETSTATE_LINUX_INTERFACE_APPLY_LAB=1 to run the isolated namespace lab")
	}
	parent, err := NamespaceFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "unshare", "--net", "--", executable, "-test.run=^TestLinuxInterfaceApplyLabChild$", "-test.v")
	cmd.Env = append(os.Environ(), "NETSTATE_LINUX_INTERFACE_APPLY_LAB_PARENT="+parent)
	reply, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated apply lab: %v\n%s", err, reply)
	}
	t.Logf("%s", reply)
}

func TestLinuxInterfaceApplyLabChild(t *testing.T) {
	parent := os.Getenv("NETSTATE_LINUX_INTERFACE_APPLY_LAB_PARENT")
	if os.Getenv("NETSTATE_LINUX_INTERFACE_APPLY_LAB") != "1" || parent == "" {
		t.Skip("requires the isolated apply lab")
	}
	fingerprint, err := NamespaceFingerprint()
	if err != nil || fingerprint == parent {
		t.Fatalf("expected a separate network namespace: %v", err)
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != 1 || links[0].Name != "lo" {
		t.Fatalf("expected an empty namespace: %v, %v", links, err)
	}
	ipPath, err := exec.LookPath("ip")
	if err != nil {
		t.Fatal(err)
	}
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		if reply, err := exec.CommandContext(t.Context(), ipPath, args...).CombinedOutput(); err != nil {
			t.Fatalf("ip %v: %v, %s", args, err, reply)
		}
	}
	run("link", "add", "lab-left", "type", "veth", "peer", "name", "lab-right")
	run("address", "add", "203.0.113.1/32", "dev", "lab-right")

	// Drop the capability for the selected writes to get real netlink rejections.
	tool := filepath.Join(t.TempDir(), "ip")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
    'link set dev lab-left mtu 1301'|'-4 address add 198.51.100.22/32 dev lab-left')
        exec %s --bounding-set=-net_admin %s "$@"
        ;;
esac
exec %s "$@"
`,
		strconv.Quote(setpriv), strconv.Quote(ipPath), strconv.Quote(ipPath))
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	lab := newInterfaceApplyLab(t, fingerprint, tool)
	lab.desired.AdminState = intent.AdminUp
	lab.apply(t, interfaceValue(interfaceResource, "adminState", intent.AdminUp), nil, state.OperationApplied)
	lab.desired.MTU = 1400
	lab.apply(t, interfaceValue(interfaceResource, "mtu", uint16(1400)), nil, state.OperationApplied)
	keep := netip.MustParsePrefix("198.51.100.1/32")
	original := netip.MustParsePrefix("192.0.2.2/24")
	lab.desired.IPv4 = &intent.CanonicalIPv4{Addresses: []netip.Prefix{original, keep}}
	lab.apply(t, addressValue(interfaceResource, lab.desired.IPv4.Addresses), nil, state.OperationApplied, state.OperationApplied)
	verifyLabInterface(t, lab.discover, fingerprint, intent.AdminUp, []netip.Prefix{original, keep})
	added := netip.MustParsePrefix("192.0.2.3/24")
	lab.desired.IPv4.Addresses = []netip.Prefix{added, keep}
	lab.apply(t, addressValue(interfaceResource, lab.desired.IPv4.Addresses), nil, state.OperationApplied, state.OperationApplied)
	verifyLabInterface(t, lab.discover, fingerprint, intent.AdminUp, []netip.Prefix{added, keep})
	lab.desired.IPv4.Addresses = []netip.Prefix{keep}
	lab.apply(t, addressValue(interfaceResource, lab.desired.IPv4.Addresses), nil, state.OperationApplied)
	lab.desired.AdminState = intent.AdminDown
	lab.apply(t, interfaceValue(interfaceResource, "adminState", intent.AdminDown), nil, state.OperationApplied)
	verifyLabInterface(t, lab.discover, fingerprint, intent.AdminDown, []netip.Prefix{keep})
	lab.desired.IPv4 = nil
	lab.apply(t, addressValue(interfaceResource, nil), nil, state.OperationApplied)
	verifyLabInterface(t, lab.discover, fingerprint, intent.AdminDown, nil)
	lab.desired.MTU = 1301
	lab.apply(t, interfaceValue(interfaceResource, "mtu", uint16(1301)), execution.ErrNotApplied, state.OperationNotApplied)
	link, err := net.InterfaceByName("lab-left")
	if err != nil || link.MTU != 1400 {
		t.Fatalf("unexpected MTU after rejection: %v, %v", link, err)
	}
	peer, err := net.InterfaceByName("lab-right")
	if err != nil {
		t.Fatal(err)
	}
	addresses, err := peer.Addrs()
	if err != nil || len(addresses) != 1 || addresses[0].String() != "203.0.113.1/32" {
		t.Fatalf("unexpected peer addresses %v, %v", addresses, err)
	}

	// The first address is applied before the kernel refuses the second.
	// The journal and fresh observation must both preserve that distinction.
	first := netip.MustParsePrefix("192.0.2.4/32")
	rejected := netip.MustParsePrefix("198.51.100.22/32")
	lab.desired.IPv4 = &intent.CanonicalIPv4{Addresses: []netip.Prefix{first, rejected}}
	lab.apply(t, addressValue(interfaceResource, lab.desired.IPv4.Addresses), execution.ErrNotApplied,
		state.OperationApplied, state.OperationNotApplied)
	verifyLabInterface(t, lab.discover, fingerprint, intent.AdminDown, []netip.Prefix{first})

	native := driver.NativeOperation{Resource: interfaceResource, Kind: setInterfaceMTU,
		Payload: json.RawMessage("{\"before\":1500,\"after\":1400}")}
	result, err := lab.writer.Execute(t.Context(), driver.OperationRequest{Target: lab.writer.Target(), Operation: native})
	if result.Outcome != driver.OutcomeNotApplied || !errors.Is(err, ErrInterfaceChanged) {
		t.Fatalf("stale setting returned %+v, %v", result, err)
	}
	run("link", "del", "dev", "lab-left")
	run("link", "add", "lab-left", "type", "veth", "peer", "name", "lab-right")
	result, err = lab.writer.Execute(t.Context(), driver.OperationRequest{Target: lab.writer.Target(), Operation: native})
	if result.Outcome != driver.OutcomeNotApplied || !errors.Is(err, discovery.ErrIdentityMismatch) {
		t.Fatalf("replacement interface returned %+v, %v", result, err)
	}
}

type interfaceApplyLab struct {
	device   intent.CanonicalDevice
	scope    []intent.ManagedResourceFields
	desired  intent.CanonicalInterface
	writer   *LocalInterfaceWriter
	discover *discovery.Service
	store    *state.Store
	gate     *preflight.Gate
	runner   *execution.Runner
}

func newInterfaceApplyLab(t *testing.T, fingerprint, ipPath string) *interfaceApplyLab {
	t.Helper()
	binding := intent.InterfaceBinding{Name: interfaceResource.Name, Native: "lab-left"}
	device := intent.CanonicalDevice{ID: interfaceDevice, Driver: ID, Interfaces: []intent.InterfaceBinding{binding}}
	enrollment := observationRequest("adminState", "mtu", "ipv4")
	opener, err := NewLocalInterfaceOpener(device, fingerprint, ipPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	writer, err := NewLocalInterfaceWriter(ctx, opener, enrollment.Scope, func(ctx context.Context, step driver.WritePrecondition) error {
		if step.Request.Operation.Resource != interfaceResource || step.Fingerprint != fingerprint {
			return preflight.ErrUnsafe
		}
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := driver.NewRegistry(interfaceLabDriver{writer: writer})
	if err != nil {
		t.Fatal(err)
	}
	discover, err := discovery.New(registry, []intent.CanonicalDevice{device}, []discovery.Enrollment{{
		Target: enrollment.Target, Fingerprint: fingerprint, Scope: enrollment.Scope,
	}}, opener, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(ctx, filepath.Join(t.TempDir(), "state"), interfaceDevice.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	gate, err := preflight.New(registry, interfaceLabPolicy{}, interfaceLabVerifier{discover: discover, writer: writer}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := execution.New(gate, store, writer, execution.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return &interfaceApplyLab{
		device: device, scope: enrollment.Scope, writer: writer, discover: discover, store: store, gate: gate, runner: runner,
		desired: intent.CanonicalInterface{Target: intent.CanonicalEndpoint{Device: interfaceDevice, Interface: binding}},
	}
}

func (l *interfaceApplyLab) apply(t *testing.T, after driver.ObservedField, wantErr error, want ...state.OperationStatus) {
	t.Helper()
	ctx := t.Context()
	observed, err := l.discover.Discover(ctx, observationRequest(after.Field))
	if err != nil || !observed.Complete || len(observed.Fields) != 1 {
		t.Fatalf("apply baseline: %+v, %v", observed, err)
	}
	keys := func(context.Context, intent.Name) ([32]byte, error) {
		return sha256.Sum256([]byte("isolated lab observations")), nil
	}
	id, err := l.store.SaveDiscoveredObservation(ctx, observed, keys)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := l.store.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	before := observed.Fields[0]
	kind := driver.ChangeUpdate
	if before.State == intent.ObservationAbsent {
		kind = driver.ChangeCreate
	} else if after.State == intent.ObservationAbsent {
		kind = driver.ChangeDelete
	}
	field := planner.Field{Device: interfaceDevice, Resource: interfaceResource, Name: after.Field}
	change := planner.Change{Field: field, Kind: kind, Before: before.Value, After: after.Value}
	schedule, err := planner.ScheduleChanges(planner.ScheduleRequest{Diff: planner.DiffResult{Changes: []planner.Change{change}},
		Evidence: map[planner.Field]planner.ChangeEvidence{field: {ManagementImpact: planner.ManagementPathUnaffected, ReferencesChecked: true}}})
	if err != nil {
		t.Fatal(err)
	}
	target := l.writer.Target()
	operations, err := l.writer.Plan(ctx, driver.PlanRequest{Target: target, Resource: interfaceResource, Change: kind,
		Before: []driver.ObservedField{before}, After: []driver.ObservedField{after}})
	if err != nil {
		t.Fatal(err)
	}
	workspace := intent.ResourceID{Workspace: interfaceDevice.Workspace,
		ResourceRef: intent.ResourceRef{Kind: intent.WorkspaceKind, Name: interfaceDevice.Workspace}}
	inputs := planner.PlanInputs{Desired: intent.CanonicalWorkspace{
		APIVersion: intent.V1Alpha1, ID: workspace, Devices: []intent.CanonicalDevice{l.device},
		Interfaces: []intent.CanonicalInterface{l.desired},
		Management: intent.CanonicalManagement{Mode: intent.ModeScoped, Deletion: intent.DeletionExplicit, Ownership: l.scope},
	}, EngineDigest: sha256.Sum256([]byte("engine")), PolicyDigest: sha256.Sum256([]byte("lab policy")),
		Targets: []planner.PlanTarget{{Device: interfaceDevice, Driver: ID,
			DriverDigest: sha256.Sum256([]byte("lab driver")), CapabilityDigest: sha256.Sum256([]byte("lab capability")),
			Snapshots: []planner.PlanSnapshot{planner.SnapshotBinding(id, snapshot)}}},
	}
	key := planner.PlanKey(sha256.Sum256([]byte("lab plan key")))
	native := map[planner.Field][]driver.NativeOperation{field: operations}
	now := time.Now().UTC()
	expiry := now.Add(time.Minute)
	artifact, err := planner.NewExecutionArtifact(key, planner.PlanRequest{Inputs: inputs, CreatedAt: now, ExpiresAt: expiry,
		Schedule: schedule, Native: native}, map[planner.Field]driver.CapabilityRequest{field: target.Capability})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.store.Update(ctx, func(w *state.Write) error {
		return w.RecordPlan(state.Plan{Digest: state.Digest(artifact.ID()), CreatedAt: now})
	}); err != nil {
		t.Fatal(err)
	}
	approval, err := l.gate.Approve(ctx, artifact, preflight.ApprovalRequest{
		Actor: "lab-owner", ConfirmedPlanID: artifact.ID(), ExpiresAt: expiry, AllowHighRisk: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	run, err := l.runner.Apply(ctx, approval, preflight.Request{Actor: "lab-owner", Artifact: data,
		Current: inputs, Key: key, Native: native, SnapshotKeys: keys})
	if !errors.Is(err, wantErr) {
		t.Fatalf("apply %s run %d: got %v, want %v", after.Field, run, err, wantErr)
	}
	journal, err := l.store.ExecutionJournal(ctx, run)
	if err != nil || journal.FinishedAt.IsZero() {
		t.Fatalf("apply journal: %+v, %v", journal, err)
	}
	var statuses []state.OperationStatus
	for _, op := range journal.Operations {
		statuses = append(statuses, op.Status)
	}
	if !slices.Equal(statuses, want) {
		t.Fatalf("apply %s recorded %v, want %v", after.Field, statuses, want)
	}
}

type interfaceLabDriver struct {
	Driver
	writer *LocalInterfaceWriter
}

func (d interfaceLabDriver) Capabilities() driver.Capabilities {
	caps := d.Driver.Capabilities()
	caps.Entries = append(caps.Entries, driver.Capability{
		CapabilityRequest: d.writer.Target().Capability, Evidence: driver.EvidenceLab, EvidenceRef: "isolated apply lab",
	})
	return caps
}

func (d interfaceLabDriver) Execute(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	return d.writer.Execute(ctx, request)
}

type interfaceLabPolicy struct{}

func (interfaceLabPolicy) Authorize(ctx context.Context, request preflight.Authorization) error {
	if request.Actor != "lab-owner" || request.Field.Resource != interfaceResource {
		return preflight.ErrAuthorization
	}
	return ctx.Err()
}

type interfaceLabVerifier struct {
	discover *discovery.Service
	writer   *LocalInterfaceWriter
}

func (v interfaceLabVerifier) Discover(ctx context.Context, request driver.ObservationRequest) (driver.Observation, error) {
	return v.discover.Discover(ctx, request)
}

func (v interfaceLabVerifier) CheckWrite(ctx context.Context, check preflight.WriteCheck) (preflight.WriteEvidence, error) {
	if check.Target != v.writer.Target() || check.Fingerprint != v.writer.opener.fingerprint {
		return preflight.WriteEvidence{}, preflight.ErrIdentity
	}
	if err := v.writer.opener.checkRelease(ctx); err != nil {
		return preflight.WriteEvidence{}, err
	}
	return preflight.WriteEvidence{Target: check.Target, Fingerprint: check.Fingerprint,
		ManagementImpact: planner.ManagementPathUnaffected, ReferencesChecked: true, RecoveryReady: true}, nil
}
