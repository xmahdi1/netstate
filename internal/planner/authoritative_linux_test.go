package planner

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

type authoritativeFixture struct{}

func (authoritativeFixture) ID() intent.DriverRef { return "fixture.authoritative" }

func (authoritativeFixture) Capabilities() driver.Capabilities {
	return driver.Capabilities{Entries: []driver.Capability{{
		CapabilityRequest: fixtureCapability(driver.FeatureInterface, intent.ModeAuthoritative),
		Evidence:          driver.EvidenceLab, EvidenceRef: "authoritative fixture",
	}}}
}

func (authoritativeFixture) Observe(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error) {
	return driver.Observation{}, errors.New("diff fixtures must not open a device")
}

func fixtureBoundary(t *testing.T) (driver.Registry, DiffRequest) {
	t.Helper()
	registry, err := driver.NewRegistry(authoritativeFixture{})
	if err != nil {
		t.Fatal(err)
	}
	desired := fixtureDesired()
	desired.Devices[0].Driver = authoritativeFixture{}.ID()
	desired.Management = intent.CanonicalManagement{
		Mode: intent.ModeAuthoritative, Deletion: intent.DeletionPrune,
		Boundaries: []intent.ManagedResourceFields{scope(uplink, "description"), scope(spare, "mtu")},
	}
	return registry, DiffRequest{Desired: desired}
}

func TestAuthoritativePruneOnlyWithinCompleteBoundary(t *testing.T) {
	store := fixtureStore(t)
	registry, request := fixtureBoundary(t)
	id := snapshotWithCapability(t, store, "lab-peer", fixtureCapability(driver.FeatureInterface, intent.ModeAuthoritative),
		present(uplink, "description", `"old note"`),
		present(spare, "mtu", "1280"),
		present(unrelated, "description", `"keep this"`),
		driver.ObservedField{Resource: unrelated, Field: "mtu", State: intent.ObservationUnknown},
	)
	request.SnapshotIDs = []int64{id}
	got, err := DiffAuthoritative(t.Context(), registry, store, fixtureKeys, request)
	want := []Change{{Field: Field{labDevice, uplink, "description"}, Kind: driver.ChangeDelete, Before: json.RawMessage(`"old note"`)}}
	if err != nil || len(got.Blockers) != 0 || !reflect.DeepEqual(got.Changes, want) {
		t.Fatalf("diff = %+v, %v, want explicit preview %+v", got, err, want)
	}
	if _, err := store.Ownership(t.Context(), labDevice, uplink, "description"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("preview claimed ownership: %v", err)
	}
	request.Desired.Management.Deletion = intent.DeletionPreserve
	got, err = DiffAuthoritative(t.Context(), registry, store, fixtureKeys, request)
	if err != nil || len(got.Blockers) != 0 || len(got.Changes) != 0 {
		t.Fatalf("preserve returned %+v, %v", got, err)
	}
}

func TestAuthoritativePruneBlocksIncompleteOrUnverifiedBoundary(t *testing.T) {
	store := fixtureStore(t)
	registry, request := fixtureBoundary(t)
	qualified := fixtureCapability(driver.FeatureInterface, intent.ModeAuthoritative)
	unqualified := qualified
	unqualified.OSRelease = "different-release"
	for _, test := range []struct {
		name       string
		capability driver.CapabilityRequest
		fields     []driver.ObservedField
		code       BlockerCode
	}{
		{"missing boundary field", qualified, nil, ObservationUnknown},
		{"unknown boundary field", qualified, []driver.ObservedField{{Resource: spare, Field: "mtu", State: intent.ObservationUnknown}}, ObservationUnknown},
		{"unqualified release", unqualified, []driver.ObservedField{present(spare, "mtu", "1280")}, UnverifiedCapability},
		{"scoped observation", fixtureCapability(driver.FeatureInterface, intent.ModeScoped), []driver.ObservedField{present(spare, "mtu", "1280")}, InvalidObservation},
	} {
		t.Run(test.name, func(t *testing.T) {
			fields := append([]driver.ObservedField{present(uplink, "description", `"old note"`)}, test.fields...)
			request.SnapshotIDs = []int64{snapshotWithCapability(t, store, "lab-peer", test.capability, fields...)}
			got, err := DiffAuthoritative(t.Context(), registry, store, fixtureKeys, request)
			if err != nil || len(got.Changes) != 0 || len(got.Blockers) == 0 || got.Blockers[0].Code != test.code {
				t.Fatalf("prune = %+v, %v, want %s and no changes", got, err, test.code)
			}
		})
	}
}

func TestAuthoritativePruneRejectsUncertifiedDriverAndFullReplacement(t *testing.T) {
	store := fixtureStore(t)
	_, request := fixtureBoundary(t)
	registry, err := driver.NewRegistry(linuxfrr.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	request.Desired.Devices[0].Driver = linuxfrr.ID
	request.SnapshotIDs = []int64{snapshotWithCapability(t, store, "lab-peer", fixtureCapability(driver.FeatureInterface, intent.ModeAuthoritative),
		present(uplink, "description", `"old note"`), present(spare, "mtu", "1280"))}
	diff, err := DiffAuthoritative(t.Context(), registry, store, fixtureKeys, request)
	if err != nil || len(diff.Changes) != 0 || len(diff.Blockers) != 2 || diff.Blockers[0].Code != UnverifiedCapability {
		t.Fatalf("uncertified preview = %+v, %v", diff, err)
	}
	replacement, err := DiffFullReplacement(t.Context(), FullReplacementRequest{Device: labDevice})
	if !errors.Is(err, ErrFullReplacementUncertified) || len(replacement.Changes) != 0 {
		t.Fatalf("replacement = %+v, %v", replacement, err)
	}
}

func TestAuthoritativeExplicitDeleteUsesBoundary(t *testing.T) {
	store := fixtureStore(t)
	registry, request := fixtureBoundary(t)
	request.Desired.Management.Deletion = intent.DeletionExplicit
	request.Delete = []intent.ManagedResourceFields{scope(unrelated, "description")}
	if _, err := DiffAuthoritative(t.Context(), registry, store, fixtureKeys, request); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("outside deletion returned %v", err)
	}
	request.Delete = []intent.ManagedResourceFields{scope(uplink, "description")}
	request.SnapshotIDs = []int64{snapshotWithCapability(t, store, "lab-peer", fixtureCapability(driver.FeatureInterface, intent.ModeAuthoritative),
		present(uplink, "description", `"old note"`), present(spare, "mtu", "1280"))}
	got, err := DiffAuthoritative(t.Context(), registry, store, fixtureKeys, request)
	if err != nil || len(got.Blockers) != 0 || len(got.Changes) != 1 || got.Changes[0].Kind != driver.ChangeDelete {
		t.Fatalf("explicit deletion = %+v, %v", got, err)
	}
}
