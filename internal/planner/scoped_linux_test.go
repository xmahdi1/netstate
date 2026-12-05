package planner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

var labWorkspace = intent.Name("lab")
var labDevice = labID(intent.DeviceKind, "edge")
var uplink = labID(intent.InterfaceKind, "uplink")
var spare = labID(intent.InterfaceKind, "spare")
var unrelated = labID(intent.InterfaceKind, "unrelated")

func labID(kind intent.Kind, name intent.Name) intent.ResourceID {
	return intent.ResourceID{Workspace: labWorkspace, ResourceRef: intent.ResourceRef{Kind: kind, Name: name}}
}

func fixtureKeys(context.Context, intent.Name) ([32]byte, error) {
	return sha256.Sum256([]byte("planner test key")), nil
}

func fixtureStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.Open(t.Context(), filepath.Join(t.TempDir(), "state"), labWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Update(t.Context(), func(w *state.Write) error { return w.RegisterResource(labDevice) }); err != nil {
		t.Fatal(err)
	}
	return store
}

func fixtureDesired() intent.CanonicalWorkspace {
	bindings := []intent.InterfaceBinding{
		{Name: uplink.Name, Native: "eth0"}, {Name: spare.Name, Native: "eth1"}, {Name: unrelated.Name, Native: "eth2"},
	}
	return intent.CanonicalWorkspace{
		APIVersion: intent.V1Alpha1, ID: labID(intent.WorkspaceKind, labWorkspace),
		Devices: []intent.CanonicalDevice{{ID: labDevice, Driver: "linux.frr", Interfaces: bindings}},
		Interfaces: []intent.CanonicalInterface{
			{Target: intent.CanonicalEndpoint{Device: labDevice, Interface: bindings[0]}, MTU: 1500},
			{Target: intent.CanonicalEndpoint{Device: labDevice, Interface: bindings[1]}, MTU: 1280},
			{Target: intent.CanonicalEndpoint{Device: labDevice, Interface: bindings[2]}, AdminState: intent.AdminUp},
		},
		Management: intent.CanonicalManagement{Mode: intent.ModeScoped, Deletion: intent.DeletionPreserve},
	}
}

func scope(resource intent.ResourceID, fields ...intent.ManagedField) intent.ManagedResourceFields {
	return intent.ManagedResourceFields{Device: labDevice, Resource: resource, Fields: fields}
}

func present(resource intent.ResourceID, field intent.ManagedField, value string) driver.ObservedField {
	return driver.ObservedField{Resource: resource, Field: field, State: intent.ObservationPresent, Value: json.RawMessage(value)}
}

func snapshot(t *testing.T, store *state.Store, fingerprint string, fields ...driver.ObservedField) int64 {
	t.Helper()
	return snapshotFeature(t, store, fingerprint, driver.FeatureInterface, fields...)
}

func snapshotFeature(t *testing.T, store *state.Store, fingerprint string, feature driver.Feature, fields ...driver.ObservedField) int64 {
	t.Helper()
	return snapshotWithCapability(t, store, fingerprint, fixtureCapability(feature, intent.ModeScoped), fields...)
}

func fixtureCapability(feature driver.Feature, mode intent.ManagementMode) driver.CapabilityRequest {
	return driver.CapabilityRequest{
		Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-read",
		Feature: feature, Operation: driver.OperationDiscover, Mode: mode,
	}
}

func snapshotWithCapability(t *testing.T, store *state.Store, fingerprint string, capability driver.CapabilityRequest, fields ...driver.ObservedField) int64 {
	t.Helper()
	complete := !slices.ContainsFunc(fields, func(field driver.ObservedField) bool {
		return field.State == intent.ObservationUnknown
	})
	id, err := store.SaveObservation(t.Context(), driver.Observation{
		Device: labDevice, Fingerprint: fingerprint, ObservedAt: time.Now().UTC(), Complete: complete,
		Capability: capability, Fields: fields,
	}, fixtureKeys)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func adopt(t *testing.T, store *state.Store, id int64, scopes ...intent.ManagedResourceFields) {
	t.Helper()
	plan, err := store.ProposeAdoption(t.Context(), id, scopes, fixtureKeys)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Adopt(t.Context(), plan, state.AdoptionApproval{
		PlanDigest: plan.Digest, ApprovedBy: "lab-operator", ApprovedAt: time.Now().UTC(),
	}, fixtureKeys); err != nil {
		t.Fatal(err)
	}
}

func TestScopedDiffPreservesUnrelatedFields(t *testing.T) {
	store := fixtureStore(t)
	id := snapshot(t, store, "lab-peer",
		present(uplink, "description", `"old note"`), present(uplink, "mtu", "1400"),
		driver.ObservedField{Resource: spare, Field: "mtu", State: intent.ObservationAbsent},
		present(unrelated, "adminState", `"down"`),
		driver.ObservedField{Resource: unrelated, Field: "description", State: intent.ObservationUnknown},
	)
	adopt(t, store, id, scope(uplink, "mtu", "description"))
	desired := fixtureDesired()
	desired.Management.Ownership = []intent.ManagedResourceFields{scope(uplink, "mtu", "description"), scope(spare, "mtu")}
	desired.Management.Deletion = intent.DeletionExplicit
	request := ScopedRequest{Desired: desired, SnapshotIDs: []int64{id}, Delete: []intent.ManagedResourceFields{scope(uplink, "description")}}
	result, err := DiffScoped(t.Context(), store, fixtureKeys, request)
	want := []Change{
		{Field: Field{labDevice, spare, "mtu"}, Kind: driver.ChangeCreate, After: json.RawMessage("1280")},
		{Field: Field{labDevice, uplink, "description"}, Kind: driver.ChangeDelete, Before: json.RawMessage(`"old note"`)},
		{Field: Field{labDevice, uplink, "mtu"}, Kind: driver.ChangeUpdate, Before: json.RawMessage("1400"), After: json.RawMessage("1500")},
	}
	if err != nil || len(result.Blockers) != 0 || !reflect.DeepEqual(result.Changes, want) {
		t.Fatalf("diff = %+v, %v, want %+v", result, err, want)
	}
	if _, err := store.Ownership(t.Context(), labDevice, spare, "mtu"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("preview claimed a newly created field: %v", err)
	}
	request.Delete = nil
	result, err = DiffScoped(t.Context(), store, fixtureKeys, request)
	if err != nil || !reflect.DeepEqual(result.Changes, []Change{want[0], want[2]}) {
		t.Fatalf("omitting the delete request did not preserve the old description: %+v, %v", result, err)
	}
}

func TestScopedDiffNoOpForEquivalentValues(t *testing.T) {
	store := fixtureStore(t)
	desired := fixtureDesired()
	desired.Interfaces[0].IPv4 = &intent.CanonicalIPv4{Addresses: []netip.Prefix{
		netip.MustParsePrefix("192.0.2.1/24"), netip.MustParsePrefix("203.0.113.1/30"),
	}}
	desired.Management.Ownership = []intent.ManagedResourceFields{scope(uplink, "mtu", "ipv4")}
	id := snapshot(t, store, "lab-peer",
		present(uplink, "mtu", "1500"),
		present(uplink, "ipv4", `{"routingContext":null,"addresses": ["203.0.113.1/30", "192.0.2.1/24"]}`),
	)
	result, err := DiffScoped(t.Context(), store, fixtureKeys, ScopedRequest{Desired: desired, SnapshotIDs: []int64{id}})
	if err != nil || len(result.Blockers) != 0 || len(result.Changes) != 0 {
		t.Fatalf("equal configuration produced %+v, %v", result, err)
	}
}

func TestScopedDiffBlocksRelevantMissingEvidence(t *testing.T) {
	store := fixtureStore(t)
	desired := fixtureDesired()
	desired.Management.Ownership = []intent.ManagedResourceFields{scope(uplink, "mtu"), scope(spare, "mtu")}
	for _, test := range []struct {
		name         string
		uplinkFields []driver.ObservedField
		code         BlockerCode
	}{
		{"missing", nil, ObservationUnknown},
		{"explicit unknown", []driver.ObservedField{{Resource: uplink, Field: "mtu", State: intent.ObservationUnknown}}, ObservationUnknown},
		{"invalid value", []driver.ObservedField{present(uplink, "mtu", `"1400"`)}, InvalidObservation},
		{"unowned", []driver.ObservedField{present(uplink, "mtu", "1400")}, OwnershipRequired},
	} {
		t.Run(test.name, func(t *testing.T) {
			fields := append(slices.Clone(test.uplinkFields), driver.ObservedField{Resource: spare, Field: "mtu", State: intent.ObservationAbsent})
			id := snapshot(t, store, "lab-peer", fields...)
			result, err := DiffScoped(t.Context(), store, fixtureKeys, ScopedRequest{Desired: desired, SnapshotIDs: []int64{id}})
			want := []Blocker{{Field: Field{labDevice, uplink, "mtu"}, Code: test.code}}
			if err != nil || len(result.Changes) != 0 || !reflect.DeepEqual(result.Blockers, want) {
				t.Fatalf("diff = %+v, %v, want blocker %+v", result, err, want)
			}
		})
	}
}

func TestScopedDiffBlocksDriftAndIdentityChanges(t *testing.T) {
	store := fixtureStore(t)
	desired := fixtureDesired()
	desired.Management.Ownership = []intent.ManagedResourceFields{scope(uplink, "mtu")}
	baseline := snapshot(t, store, "lab-peer", present(uplink, "mtu", "1400"))
	adopt(t, store, baseline, scope(uplink, "mtu"))
	for _, test := range []struct {
		name  string
		peer  string
		field driver.ObservedField
		code  BlockerCode
	}{
		{"external change", "lab-peer", present(uplink, "mtu", "1300"), ExternalDrift},
		{"external removal", "lab-peer", driver.ObservedField{Resource: uplink, Field: "mtu", State: intent.ObservationAbsent}, ExternalDrift},
		{"different device", "replacement", present(uplink, "mtu", "1400"), IdentityMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := snapshot(t, store, test.peer, test.field)
			result, err := DiffScoped(t.Context(), store, fixtureKeys, ScopedRequest{Desired: desired, SnapshotIDs: []int64{id}})
			if err != nil || len(result.Changes) != 0 || len(result.Blockers) != 1 || result.Blockers[0].Code != test.code {
				t.Fatalf("diff = %+v, %v, want %s", result, err, test.code)
			}
		})
	}
}

func TestScopedDiffRequiresAnExplicitInScopeRemoval(t *testing.T) {
	store := fixtureStore(t)
	desired := fixtureDesired()
	desired.Management.Ownership = []intent.ManagedResourceFields{scope(uplink, "description")}
	id := snapshot(t, store, "lab-peer", present(uplink, "description", `"keep me"`))
	request := ScopedRequest{Desired: desired, SnapshotIDs: []int64{id}, Delete: []intent.ManagedResourceFields{scope(uplink, "description")}}
	if _, err := DiffScoped(t.Context(), store, fixtureKeys, request); !errors.Is(err, ErrUnsupportedPolicy) {
		t.Fatalf("delete under preserve returned %v", err)
	}
	request.Desired.Management.Deletion = intent.DeletionExplicit
	request.Delete = []intent.ManagedResourceFields{scope(unrelated, "description")}
	if _, err := DiffScoped(t.Context(), store, fixtureKeys, request); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("delete outside declared ownership returned %v", err)
	}
	request.Delete = []intent.ManagedResourceFields{scope(uplink, "description")}
	result, err := DiffScoped(t.Context(), store, fixtureKeys, request)
	if err != nil || len(result.Changes) != 0 || len(result.Blockers) != 1 || result.Blockers[0].Code != OwnershipRequired {
		t.Fatalf("delete without persisted owner returned %+v, %v", result, err)
	}
}

func TestScopedDiffCombinesDisjointFeatureSnapshots(t *testing.T) {
	store := fixtureStore(t)
	desired := fixtureDesired()
	route := labID(intent.StaticRouteKind, "remote")
	segment := labID(intent.SegmentKind, "office")
	desired.StaticRoutes = []intent.CanonicalStaticRoute{{
		ID: route, Destination: netip.MustParsePrefix("198.51.100.0/24"), NextHop: netip.MustParseAddr("203.0.113.2"),
		Egress: desired.Interfaces[0].Target,
	}}
	desired.Segments = []intent.CanonicalSegment{{ID: segment, VLANID: 100, Members: []intent.ResourceID{labDevice}}}
	desired.Management.Ownership = []intent.ManagedResourceFields{
		scope(route, "nextHop", "routingContext"), scope(segment, "vlanId"), scope(uplink, "mtu"),
	}
	interfaceID := snapshot(t, store, "lab-peer", present(uplink, "mtu", "1500"))
	routeID := snapshotFeature(t, store, "lab-peer", driver.FeatureStaticRoute,
		present(route, "routingContext", "null"), present(route, "nextHop", `"203.0.113.2"`))
	segmentID := snapshotFeature(t, store, "lab-peer", driver.FeatureVLAN,
		driver.ObservedField{Resource: segment, Field: "vlanId", State: intent.ObservationAbsent})
	request := ScopedRequest{Desired: desired, SnapshotIDs: []int64{interfaceID, routeID, segmentID}}
	result, err := DiffScoped(t.Context(), store, fixtureKeys, request)
	want := []Change{{Field: Field{labDevice, segment, "vlanId"}, Kind: driver.ChangeCreate, After: json.RawMessage("100")}}
	if err != nil || len(result.Blockers) != 0 || !reflect.DeepEqual(result.Changes, want) {
		t.Fatalf("diff = %+v, %v, want %+v", result, err, want)
	}
	slices.Reverse(request.SnapshotIDs)
	second, err := DiffScoped(t.Context(), store, fixtureKeys, request)
	if err != nil || !reflect.DeepEqual(second, result) {
		t.Fatalf("snapshot order changed result to %+v, %v", second, err)
	}
	request.SnapshotIDs = append(request.SnapshotIDs, interfaceID)
	result, err = DiffScoped(t.Context(), store, fixtureKeys, request)
	if err != nil || len(result.Changes) != 0 || len(result.Blockers) != 1 || result.Blockers[0].Code != InvalidObservation {
		t.Fatalf("overlapping snapshots returned %+v, %v", result, err)
	}
}
