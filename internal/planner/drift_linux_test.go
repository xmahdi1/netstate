package planner

import (
	"slices"
	"testing"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func TestDriftClassifiesBaselineDesiredAndUnknownFields(t *testing.T) {
	store := fixtureStore(t)
	base := snapshot(t, store, "lab-peer",
		present(uplink, "mtu", "1400"), present(unrelated, "adminState", `"up"`))
	adopt(t, store, base, scope(uplink, "mtu"), scope(unrelated, "adminState"))
	current := snapshot(t, store, "lab-peer",
		present(uplink, "mtu", "1400"), present(unrelated, "adminState", `"down"`),
		present(uplink, "description", `"private external note"`),
		driver.ObservedField{Resource: spare, Field: "ipv4", State: intent.ObservationUnknown},
	)
	desired := fixtureDesired()
	desired.Management.Ownership = []intent.ManagedResourceFields{scope(uplink, "mtu"), scope(unrelated, "adminState")}
	unmanaged := Field{Device: labDevice, Resource: uplink, Name: "description"}
	unknown := Field{Device: labDevice, Resource: spare, Name: "ipv4"}
	got, err := ClassifyDrift(t.Context(), store, fixtureKeys, DiffRequest{Desired: desired, SnapshotIDs: []int64{current}}, []Field{unknown, unmanaged})
	if err != nil || len(got) != 4 {
		t.Fatalf("drift = %+v, %v", got, err)
	}
	for _, test := range []struct {
		field Field
		class DriftClass
		owned bool
	}{
		{Field{Device: labDevice, Resource: uplink, Name: "mtu"}, DriftDesired, true},
		{Field{Device: labDevice, Resource: unrelated, Name: "adminState"}, DriftExternal, true},
		{unmanaged, DriftUnmanaged, false},
		{unknown, DriftUnknown, false},
	} {
		i := slices.IndexFunc(got, func(field DriftField) bool { return field.Field == test.field })
		if i < 0 || got[i].Class != test.class || got[i].Owned != test.owned {
			t.Fatalf("field %+v = %+v, want %s", test.field, got, test.class)
		}
		if test.field == unmanaged && (!got[i].Redacted || len(got[i].Observed) != 0) {
			t.Fatal("unmanaged description was not redacted")
		}
	}
}
