package srlinux

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
	"github.com/xmahdi1/netstate/internal/transport"
)

var writeLabPrefix = netip.MustParsePrefix("198.18.35.0/24")
var writeLabRoute = intent.ResourceID{Workspace: labDevice.Workspace, ResourceRef: intent.ResourceRef{
	Kind: intent.StaticRouteKind, Scope: labDevice.Scope, Name: "write-fixture",
}}

func TestSRLinuxScopedWriteContract(t *testing.T) {
	interfaces := &InterfaceWriter{
		opener: &InterfaceOpener{target: interfaceRequest(labPort, "ipv4").Target,
			ports: map[intent.ResourceID]string{labPort: "ethernet-1/1"}},
		scope: map[intent.ResourceID]map[intent.ManagedField]bool{labPort: {"ipv4": true}},
	}
	for _, operation := range []driver.NativeOperation{
		{Resource: labPort, Kind: "replace-device", Payload: json.RawMessage("{}")},
		{Resource: labPort, Kind: writeInterfaceAdmin, Payload: json.RawMessage("{\"before\":\"down\",\"after\":\"up\"}")},
		{Resource: labPort, Kind: writeInterfaceIPv4, Payload: json.RawMessage("{\"before\":[],\"after\":[\"203.0.113.1/30\"],\"root\":true}")},
		{Resource: labPort, Kind: writeInterfaceIPv4, Payload: json.RawMessage("{\"before\":[],\"after\":[\"2001:db8::1/64\"]}")},
		{Resource: labPort, Kind: writeInterfaceIPv4, Payload: json.RawMessage("{\"before\":[],\"after\":[\"192.0.2.9/32\"]}")},
	} {
		result, err := interfaces.Execute(t.Context(), driver.OperationRequest{Target: interfaces.Target(), Operation: operation})
		if !errors.Is(err, driver.ErrUnsupportedFeature) || result.Outcome != driver.OutcomeNotApplied {
			t.Fatalf("unsupported interface operation returned %+v, %v", result, err)
		}
	}
	address := netip.MustParsePrefix("203.0.113.1/30")
	before, after := testIPv4(labPort, nil), testIPv4(labPort, []netip.Prefix{address})
	ops, err := interfaces.Plan(t.Context(), driver.PlanRequest{Target: interfaces.Target(), Resource: labPort, Change: driver.ChangeCreate,
		Before: []driver.ObservedField{before}, After: []driver.ObservedField{after}})
	if err != nil || len(ops) != 1 || ops[0].Kind != writeInterfaceIPv4 {
		t.Fatalf("address plan returned %+v, %v", ops, err)
	}
	hop := RouteNextHop{Group: "fixture", Gateway: netip.MustParseAddr("203.0.113.2"),
		Egress: intent.InterfaceBinding{Name: labPort.Name, Native: "ethernet-1/1"}}
	routes := &StaticRouteWriter{
		opener: &StaticRouteOpener{target: driver.Target{Device: labDevice, Capability: routeDiscovery},
			prefixes: map[intent.ResourceID]netip.Prefix{writeLabRoute: writeLabPrefix}},
		scope: map[intent.ResourceID]map[string]RouteNextHop{writeLabRoute: {"fixture": hop}},
	}
	plan := driver.PlanRequest{Target: routes.Target(), Resource: writeLabRoute, Change: driver.ChangeCreate,
		Before: testRouteFields(nil), After: testRouteFields(&hop)}
	ops, err = routes.Plan(t.Context(), plan)
	if err != nil || len(ops) != 1 || ops[0].Kind != writeStaticRoute {
		t.Fatalf("route plan returned %+v, %v", ops, err)
	}
	plan.After[2].State = intent.ObservationUnknown
	if _, err := routes.Plan(t.Context(), plan); !errors.Is(err, driver.ErrUnsupportedFeature) {
		t.Fatalf("unknown egress returned %v", err)
	}
	request := driver.OperationRequest{Target: routes.Target(), Operation: driver.NativeOperation{
		Resource: writeLabRoute, Kind: writeStaticRoute, Payload: json.RawMessage("{\"prefix\":\"0.0.0.0/0\",\"after\":\"fixture\"}"),
	}}
	result, err := routes.Execute(t.Context(), request)
	if !errors.Is(err, driver.ErrUnsupportedFeature) || result.Outcome != driver.OutcomeNotApplied {
		t.Fatalf("unbound prefix returned %+v, %v", result, err)
	}
}

func TestSRLinuxScopedApplyLab(t *testing.T) {
	dir := os.Getenv("NETSTATE_SRLINUX_APPLY_LAB_DIR")
	if dir == "" {
		t.Skip("run in the isolated SR Linux write lab")
	}
	address, err := netip.ParseAddrPort(os.Getenv("NETSTATE_SRLINUX_LAB_ADDRESS"))
	if err != nil || address != netip.MustParseAddrPort("192.0.2.1:57400") {
		t.Fatal("expected the isolated lab peer")
	}
	verifier, readAuth, writeAuth := writeLabTransport(t, dir, address)
	spare := labPort
	spare.Name = "spare"
	binding := intent.InterfaceBinding{Name: labPort.Name, Native: "ethernet-1/1"}
	device := intent.CanonicalDevice{ID: labDevice, Driver: ID, CredentialRef: readAuth.CredentialRef,
		Interfaces: []intent.InterfaceBinding{binding, {Name: spare.Name, Native: "ethernet-1/2"}}}
	interfaceOpener, err := NewInterfaceOpener(device, verifier, readAuth)
	if err != nil {
		t.Fatal(err)
	}
	scope := []intent.ManagedResourceFields{
		{Device: labDevice, Resource: labPort, Fields: []intent.ManagedField{"ipv4"}},
		{Device: labDevice, Resource: spare, Fields: []intent.ManagedField{"adminState"}},
	}
	interfaceWriter, err := NewInterfaceWriter(interfaceOpener, writeAuth, scope, true)
	if err != nil {
		t.Fatal(err)
	}
	routeOpener, err := NewStaticRouteOpener(device, verifier, readAuth, RouteEnrollment{
		Prefixes: map[intent.ResourceID]netip.Prefix{writeLabRoute: writeLabPrefix}, CompleteReadAccess: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	first := RouteNextHop{Group: "apply-group-one", Gateway: netip.MustParseAddr("203.0.113.2"), Egress: binding}
	second := RouteNextHop{Group: "apply-group-two", Gateway: netip.MustParseAddr("203.0.113.6"), Egress: binding}
	routeWriter, err := NewStaticRouteWriter(routeOpener, interfaceOpener, writeAuth,
		[]RouteWriteScope{{Resource: writeLabRoute, NextHops: []RouteNextHop{first, second}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	store, err := state.Open(ctx, t.TempDir()+"/state", labDevice.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	original := []netip.Prefix{
		netip.MustParsePrefix("198.51.100.1/24"), netip.MustParsePrefix("203.0.113.1/30"), netip.MustParsePrefix("203.0.113.5/30"),
	}
	changed := append([]netip.Prefix{netip.MustParsePrefix("192.0.2.9/30")}, original...)
	admin := func(value string) driver.ObservedField {
		payload, _ := json.Marshal(value)
		return driver.ObservedField{Resource: spare, Field: "adminState", State: intent.ObservationPresent, Value: payload}
	}
	applyInterface := func(w *InterfaceWriter, before, after driver.ObservedField, want error) {
		t.Helper()
		testWrite(t, store, w, driver.PlanRequest{Target: w.Target(), Resource: before.Resource, Change: driver.ChangeUpdate,
			Before: []driver.ObservedField{before}, After: []driver.ObservedField{after}}, want)
	}
	applyRoute := func(kind driver.ChangeKind, before, after *RouteNextHop) {
		t.Helper()
		testWrite(t, store, routeWriter, driver.PlanRequest{Target: routeWriter.Target(), Resource: writeLabRoute, Change: kind,
			Before: testRouteFields(before), After: testRouteFields(after)}, nil)
	}
	switch phase := os.Getenv("NETSTATE_SRLINUX_APPLY_PHASE"); phase {
	case "create":
		denied := writeAuth
		denied.User = "netstate-deny"
		blocked, err := NewInterfaceWriter(interfaceOpener, denied, scope, true)
		if err != nil {
			t.Fatal(err)
		}
		applyInterface(blocked, admin("down"), admin("up"), transport.ErrGNMISetRejected)
		applyInterface(interfaceWriter, admin("down"), admin("up"), nil)
		applyInterface(interfaceWriter, admin("down"), admin("up"), ErrWritePrecondition)
		applyInterface(interfaceWriter, testIPv4(labPort, original), testIPv4(labPort, changed), nil)
		applyRoute(driver.ChangeCreate, nil, &first)
	case "update":
		applyInterface(interfaceWriter, testIPv4(labPort, changed), testIPv4(labPort, original), nil)
		applyRoute(driver.ChangeUpdate, &first, &second)
	case "delete":
		applyRoute(driver.ChangeDelete, &second, nil)
		applyInterface(interfaceWriter, admin("up"), admin("down"), nil)
	default:
		t.Fatalf("unexpected apply lab phase %q", phase)
	}
}

type labWriteResolver map[intent.CredentialRef]transport.Secret

func (r labWriteResolver) Resolve(_ context.Context, ref intent.CredentialRef) (transport.Secret, error) {
	secret, ok := r[ref]
	if !ok {
		return transport.Secret{}, transport.ErrUnauthorized
	}
	return secret, nil
}

func writeLabTransport(t *testing.T, dir string, address netip.AddrPort) (*transport.Verifier, transport.GNMIAuthentication, transport.GNMIWriteAuthentication) {
	t.Helper()
	cert := labFile(t, dir, "server.pem")
	root := x509.NewCertPool()
	block, _ := pem.Decode(cert)
	if block == nil || !root.AppendCertsFromPEM(cert) {
		t.Fatal("expected the isolated server certificate")
	}
	read := transport.GNMIAuthentication{User: "netstate-read", CredentialRef: "secret://lab/srlinux",
		Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes))}
	write := transport.GNMIWriteAuthentication{ReadAccount: read, User: "netstate-write", CredentialRef: "secret://lab/srlinux-write"}
	resolver := labWriteResolver{
		read.CredentialRef:  transport.NewSecret(strings.TrimSpace(string(labFile(t, dir, "reader.pass")))),
		write.CredentialRef: transport.NewSecret(strings.TrimSpace(string(labFile(t, dir, "writer.pass")))),
	}
	verifier, err := transport.NewVerifier(nil, []transport.TLSEnrollment{{
		Endpoint: transport.Endpoint{Device: labDevice, Address: address}, ServerName: "srl-test", Roots: root,
	}}, resolver, 25*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return verifier, read, write
}

func testIPv4(resource intent.ResourceID, addresses []netip.Prefix) driver.ObservedField {
	return testWriteField(resource, "ipv4", intent.CanonicalIPv4{Addresses: addresses}, len(addresses) != 0)
}

func testRouteFields(hop *RouteNextHop) []driver.ObservedField {
	values := []struct {
		name intent.ManagedField
		data any
	}{{"destination", writeLabPrefix}, {"nextHop", nil}, {"egress", nil}, {"routingContext", nil}}
	if hop != nil {
		values[1].data = hop.Gateway
		values[2].data = intent.CanonicalEndpoint{Device: labDevice, Interface: hop.Egress}
	}
	var fields []driver.ObservedField
	for _, value := range values {
		fields = append(fields, testWriteField(writeLabRoute, value.name, value.data, hop != nil))
	}
	return fields
}

func testWriteField(resource intent.ResourceID, name intent.ManagedField, value any, present bool) driver.ObservedField {
	field := driver.ObservedField{Resource: resource, Field: name, State: intent.ObservationAbsent}
	if present {
		field.State = intent.ObservationPresent
		field.Value, _ = json.Marshal(value)
	}
	return field
}

type plannerExecutor interface {
	driver.Planner
	driver.Executor
}

func testWrite(t *testing.T, store *state.Store, writer plannerExecutor, plan driver.PlanRequest, want error) {
	t.Helper()
	ctx := t.Context()
	ops, err := writer.Plan(ctx, plan)
	if err != nil || len(ops) != 1 {
		t.Fatalf("build %s operation: %+v, %v", plan.Change, ops, err)
	}
	digest := sha256.Sum256(append([]byte(ops[0].Kind), ops[0].Payload...))
	if err := store.Update(ctx, func(w *state.Write) error {
		return w.RecordPlan(state.Plan{Digest: digest, CreatedAt: time.Now()})
	}); err != nil && !errors.Is(err, state.ErrConflict) {
		t.Fatal(err)
	}
	run, err := store.BeginExecution(ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Prepare(ctx, []state.OperationIntent{{
		Device: plan.Target.Device, Resource: plan.Resource, Digest: digest,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := run.StartOperation(ctx, 0, digest); err != nil {
		t.Fatal(err)
	}
	result, observed := writer.Execute(ctx, driver.OperationRequest{Target: plan.Target, Operation: ops[0]})
	status := state.OperationUnknown
	switch result.Outcome {
	case driver.OutcomeApplied:
		status = state.OperationApplied
	case driver.OutcomeNotApplied:
		status = state.OperationNotApplied
	}
	if err := run.RecordOutcome(ctx, 0, status); err != nil {
		t.Fatal(err)
	}
	expected := state.OperationApplied
	if want != nil {
		expected = state.OperationNotApplied
	}
	if status != expected || !errors.Is(observed, want) {
		t.Fatalf("approved %s on %s recorded %s, error %v", plan.Change, plan.Resource.Name, status, observed)
	}
	if err := run.Finish(ctx); err != nil {
		t.Fatal(err)
	}
}
