package state

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

func TestAdoptApprovedSnapshotScope(t *testing.T) {
	dir := privateTestDirectory(t)
	store := openTestStore(t, dir)
	fixture := observedFixture()
	id := saveFixture(t, store, fixture)
	port := fixture.Fields[0].Resource
	scope := func(fields ...intent.ManagedField) []intent.ManagedResourceFields {
		return []intent.ManagedResourceFields{{Device: fixture.Device, Resource: port, Fields: fields}}
	}
	plan, err := store.ProposeAdoption(t.Context(), id, scope("mtu"), fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Ownership(t.Context(), fixture.Device, port, "mtu"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("preview created ownership: %v", err)
	}
	approval := AdoptionApproval{
		PlanDigest: plan.Digest, ApprovedBy: "lab-operator", ApprovedAt: fixture.ObservedAt.Add(time.Minute),
	}
	if err := store.Adopt(t.Context(), plan, AdoptionApproval{}, fixtureKey); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("missing approval got %v", err)
	}
	tampered := plan
	tampered.Scope = scope("adminState")
	if err := store.Adopt(t.Context(), tampered, approval, fixtureKey); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("changed scope got %v", err)
	}
	tampered = plan
	tampered.SnapshotID = saveFixture(t, store, fixture)
	if err := store.Adopt(t.Context(), tampered, approval, fixtureKey); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("changed snapshot got %v", err)
	}
	if err := store.Adopt(t.Context(), plan, approval, fixtureKey); err != nil {
		t.Fatal(err)
	}
	if err := store.Adopt(t.Context(), plan, approval, fixtureKey); !errors.Is(err, ErrConflict) {
		t.Fatalf("replayed approval got %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = openTestStore(t, dir)
	owned, err := store.Ownership(t.Context(), fixture.Device, port, "mtu")
	want := Ownership{Device: fixture.Device, Resource: port, Field: "mtu", ClaimedAt: approval.ApprovedAt, Adoption: plan.Digest}
	if err != nil || owned != want {
		t.Fatalf("ownership = %+v, %v, want %+v", owned, err, want)
	}
	if _, err := store.Ownership(t.Context(), fixture.Device, port, "adminState"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unselected observed field got ownership: %v", err)
	}
	audit, err := store.Adoption(t.Context(), owned.Adoption)
	if err != nil || !reflect.DeepEqual(audit, Adoption{Plan: plan, Approval: approval}) {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
	snapshot, err := store.Observation(t.Context(), audit.Plan.SnapshotID, fixtureKey)
	if err != nil || !reflect.DeepEqual(snapshot, fixture) {
		t.Fatalf("audit did not lead back to the original snapshot: %+v, %v", snapshot, err)
	}
}

func TestAdoptRequiresPresentField(t *testing.T) {
	store := openTestStore(t, privateTestDirectory(t))
	fixture := observedFixture()
	id := saveFixture(t, store, fixture)
	port := fixture.Fields[0].Resource
	for _, field := range []intent.ManagedField{"description", "ipv4", "switching"} {
		_, err := store.ProposeAdoption(t.Context(), id, []intent.ManagedResourceFields{{
			Device: fixture.Device, Resource: port, Fields: []intent.ManagedField{field},
		}}, fixtureKey)
		if !errors.Is(err, ErrUnobservedField) {
			t.Errorf("adoption of %q returned %v", field, err)
		}
	}
}

func TestAdoptOverlapRollsBackOwnershipAndAudit(t *testing.T) {
	store := openTestStore(t, privateTestDirectory(t))
	fixture := observedFixture()
	id := saveFixture(t, store, fixture)
	port := fixture.Fields[0].Resource
	propose := func(scopes ...intent.ManagedResourceFields) AdoptionPlan {
		t.Helper()
		plan, err := store.ProposeAdoption(t.Context(), id, scopes, fixtureKey)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	adopt := func(plan AdoptionPlan) error {
		return store.Adopt(t.Context(), plan, AdoptionApproval{
			PlanDigest: plan.Digest, ApprovedBy: "lab-operator", ApprovedAt: fixture.ObservedAt.Add(time.Minute),
		}, fixtureKey)
	}
	mtu := intent.ManagedResourceFields{Device: fixture.Device, Resource: port, Fields: []intent.ManagedField{"mtu"}}
	admin := intent.ManagedResourceFields{Device: fixture.Device, Resource: port, Fields: []intent.ManagedField{"adminState"}}
	mtuPlan := propose(mtu)
	if err := adopt(mtuPlan); err != nil {
		t.Fatal(err)
	}
	batch := propose(mtu, admin)
	if reversed := propose(admin, mtu); reversed.Digest != batch.Digest {
		t.Fatal("equivalent scopes produced different approval digests")
	}
	if err := adopt(batch); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping batch returned %v", err)
	}
	if _, err := store.Ownership(t.Context(), fixture.Device, port, "adminState"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("conflicting batch left a claim: %v", err)
	}
	if _, err := store.Adoption(t.Context(), batch.Digest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("conflicting batch left an audit row: %v", err)
	}
	if owned, err := store.Ownership(t.Context(), fixture.Device, port, "mtu"); err != nil || owned.Adoption != mtuPlan.Digest {
		t.Fatalf("existing claim changed: %+v, %v", owned, err)
	}
}
