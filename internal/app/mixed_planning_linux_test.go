package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

// The fixtures stand in for the adapter read sessions. Discovery still
// authorizes each exact target and the real driver normalizes each reply.
func TestMixedDiscoveryAndPlan(t *testing.T) {
	root := t.TempDir()
	manifest := filepath.Join(root, "netstate.yaml")
	network := filepath.Join(root, "network.yaml")
	const workspace = `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: mixed-ipv4}
spec:
  sources: [network.yaml]
  management:
    ownership:
      - device: {name: linux-edge}
        resource: {kind: Interface, name: transit}
        fields: [adminState, ipv4]
      - device: {name: srl-edge}
        resource: {kind: Interface, name: transit}
        fields: [adminState, ipv4]
      - device: {name: linux-edge}
        resource: {kind: StaticRoute, name: linux-to-srl}
        fields: [destination, nextHop]
      - device: {name: srl-edge}
        resource: {kind: StaticRoute, name: srl-to-linux}
        fields: [destination, nextHop]
`
	source, err := os.ReadFile("../../labs/mixed/intent/network.yaml")
	if err != nil {
		t.Fatal(err)
	}
	writeMixedInput(t, manifest, []byte(workspace))
	writeMixedInput(t, network, source)
	desired, err := intent.LoadCanonicalWorkspace(manifest)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := builtInDrivers()
	if err != nil {
		t.Fatal(err)
	}

	key := sha256.Sum256([]byte("mixed fixture snapshot key"))
	keyFile := filepath.Join(root, "snapshot.key")
	writeMixedInput(t, keyFile, key[:])
	directory := filepath.Join(root, "state")
	store, err := state.Open(t.Context(), directory, desired.ID.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var ids []int64
	for _, scope := range desired.Management.Ownership {
		id := saveMixedObservation(t, registry, desired, store, state.FileSnapshotKeys(keyFile), scope)
		ids = append(ids, id)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(directory, "state.db")
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	request := PlanningRequest{Manifest: manifest, StateDir: directory, KeyFile: keyFile, SnapshotIDs: ids, MaxAge: time.Minute}
	service := New("fixture")
	view, err := service.PreviewPlan(t.Context(), request, "", now)
	if err != nil || len(view.Plan.Binding.Targets) != 2 || len(view.Plan.Changes) != 0 || len(view.Plan.Blockers) != 0 {
		t.Fatalf("mixed plan did not converge: %+v, %v", view, err)
	}

	reversed := request
	reversed.SnapshotIDs = slices.Clone(ids)
	slices.Reverse(reversed.SnapshotIDs)
	repeat, err := service.PreviewPlan(t.Context(), reversed, "", now)
	if err != nil || repeat.ID != view.ID {
		t.Fatalf("snapshot ordering changed the plan ID: %x, %v", repeat.ID, err)
	}

	drift, err := service.Drift(t.Context(), request, now)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[planner.DriftClass]int)
	for _, field := range drift.Fields {
		counts[field.Class]++
	}
	if counts[planner.DriftInSync] != 8 || counts[planner.DriftUnmanaged] != 2 || counts[planner.DriftUnknown] != 2 ||
		len(drift.Fields) != 12 {
		t.Fatalf("unexpected drift classification: %+v", drift.Fields)
	}

	partial := request
	partial.SnapshotIDs = slices.Clone(ids)
	for i, scope := range desired.Management.Ownership {
		if scope.Resource.Name == "srl-to-linux" {
			partial.SnapshotIDs = slices.Delete(partial.SnapshotIDs, i, i+1)
			break
		}
	}
	blocked, err := service.PreviewPlan(t.Context(), partial, "", now)
	if err != nil || len(blocked.Plan.Changes) != 0 || len(blocked.Plan.Proposals) != 0 || len(blocked.Plan.Blockers) != 2 {
		t.Fatalf("expected a missing SR Linux route observation to block the mixed plan: %+v, %v", blocked, err)
	}
	for _, blocker := range blocked.Plan.Blockers {
		if blocker.Device.Name != "srl-edge" || blocker.Code != planner.ObservationUnknown {
			t.Fatalf("unexpected mixed blocker: %+v", blocker)
		}
	}
	if _, err := service.PreviewPlan(t.Context(), request, "", now.Add(request.MaxAge)); !errors.Is(err, ErrStaleObservation) {
		t.Fatalf("stale mixed observations returned %v", err)
	}
	updated := bytes.Replace(source, []byte("adminState: up"), []byte("adminState: down"), 1)
	writeMixedInput(t, network, updated)
	proposal, err := service.PreviewPlan(t.Context(), request, "", now)
	if err != nil || len(proposal.Plan.Changes) != 0 || len(proposal.Plan.Proposals) != 2 || len(proposal.Plan.Blockers) != 2 {
		t.Fatalf("expected an unscheduled interface change for each platform: %+v, %v", proposal, err)
	}
	for i, device := range []intent.Name{"linux-edge", "srl-edge"} {
		change := proposal.Plan.Proposals[i]
		blocker := proposal.Plan.Blockers[i]
		if change.Device.Name != device || change.Name != "adminState" || change.Kind != driver.ChangeUpdate ||
			string(change.Before) != `"up"` || string(change.After) != `"down"` ||
			blocker.Field != change.Field || blocker.Code != planner.UnverifiedManagement {
			t.Fatalf("unexpected proposal or blocker: %+v, %+v", change, blocker)
		}
	}

	after, err := os.ReadFile(db)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("mixed planning altered the database: %v", err)
	}
}

func saveMixedObservation(t *testing.T, registry driver.Registry, desired intent.CanonicalWorkspace,
	store *state.Store, keys state.SnapshotKeyProvider, scope intent.ManagedResourceFields) int64 {
	t.Helper()
	deviceIndex := slices.IndexFunc(desired.Devices, func(device intent.CanonicalDevice) bool { return device.ID == scope.Device })
	if deviceIndex < 0 {
		t.Fatalf("fixture target is missing: %+v", scope.Device)
	}
	implementation, err := registry.Lookup(desired.Devices[deviceIndex].Driver)
	if err != nil {
		t.Fatal(err)
	}
	feature, extra, reply := mixedObservationReply(t, scope)
	entries := implementation.Capabilities().Entries
	index := slices.IndexFunc(entries, func(entry driver.Capability) bool {
		return entry.Feature == feature && entry.Operation == driver.OperationDiscover && entry.Mode == intent.ModeScoped
	})
	if index < 0 {
		t.Fatalf("missing discovery profile for %s on %s", feature, scope.Device.Name)
	}
	allFields := scope
	allFields.Fields = append(slices.Clone(scope.Fields), extra)
	target := driver.Target{Device: scope.Device, Capability: entries[index].CapabilityRequest}
	fingerprint := "fixture-" + string(scope.Device.Name)
	session := &mixedReadSession{target: target, resource: scope.Resource, reply: reply, identity: discovery.Identity{
		Fingerprint: fingerprint, Platform: target.Capability.Platform, OSRelease: target.Capability.OSRelease,
	}}
	service, err := discovery.New(registry, desired.Devices, []discovery.Enrollment{{
		Target: target, Fingerprint: fingerprint, Scope: []intent.ManagedResourceFields{allFields},
	}}, session, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	observation, err := service.Discover(t.Context(), driver.ObservationRequest{Target: target, Scope: []intent.ManagedResourceFields{allFields}})
	if err != nil || session.reads != 1 || !session.closed {
		t.Fatalf("observe %s: reads=%d, closed=%t, %v", scope.Resource.Name, session.reads, session.closed, err)
	}
	id, err := store.SaveDiscoveredObservation(t.Context(), observation, keys)
	if err != nil {
		t.Fatal(err)
	}
	adoption, err := store.ProposeAdoption(t.Context(), id, []intent.ManagedResourceFields{scope}, keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Adopt(t.Context(), adoption, state.AdoptionApproval{
		PlanDigest: adoption.Digest, ApprovedBy: "lab-operator", ApprovedAt: time.Now().UTC(),
	}, keys); err != nil {
		t.Fatal(err)
	}
	return id
}

func mixedObservationReply(t *testing.T, scope intent.ManagedResourceFields) (driver.Feature, intent.ManagedField, string) {
	t.Helper()
	switch scope.Resource.Name {
	case "linux-to-srl":
		return driver.FeatureStaticRoute, "egress", `{"state":2,"prefix":"192.0.2.0/24","gateway":"203.0.113.1","egress":{"name":"transit","native":"transit"}}`
	case "srl-to-linux":
		return driver.FeatureStaticRoute, "egress", `{"state":2,"prefix":"198.51.100.0/24","gateway":"203.0.113.2"}`
	case "transit":
		if scope.Device.Name == "linux-edge" {
			return driver.FeatureInterface, "mtu", `[{"ifindex":3,"ifname":"transit","flags":["UP"],"mtu":1400,"addr_info":[{"family":"inet","local":"203.0.113.2","prefixlen":30}]}]`
		}
		if scope.Device.Name == "srl-edge" {
			return driver.FeatureInterface, "description", `{"adminState":"enable","ipv4":{"admin-state":"enable","address":[{"ip-prefix":"203.0.113.1/30"}]}}`
		}
	}
	t.Fatalf("no fixture reply for %+v", scope)
	return "", "", ""
}

type mixedReadSession struct {
	target   driver.Target
	resource intent.ResourceID
	reply    string
	identity discovery.Identity
	reads    int
	closed   bool
}

func (s *mixedReadSession) OpenReadOnly(_ context.Context, target driver.Target) (discovery.ReadSession, error) {
	if target != s.target {
		return nil, discovery.ErrDenied
	}
	return s, nil
}

func (s *mixedReadSession) Identity(context.Context) (discovery.Identity, error) {
	return s.identity, nil
}

func (s *mixedReadSession) ReadResource(_ context.Context, resource intent.ResourceID, _ []intent.ManagedField) ([]byte, error) {
	if resource != s.resource {
		return nil, discovery.ErrDenied
	}
	s.reads++
	return []byte(s.reply), nil
}

func (s *mixedReadSession) Close() error {
	s.closed = true
	return nil
}

func writeMixedInput(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
