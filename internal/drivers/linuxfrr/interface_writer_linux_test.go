package linuxfrr

import (
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func TestLinuxInterfaceWriteContract(t *testing.T) {
	writer := LocalInterfaceWriter{
		opener: &LocalInterfaceOpener{
			target:   driver.Target{Device: interfaceDevice},
			bindings: map[intent.ResourceID]intent.NativeInterface{interfaceResource: "lab-left"},
		},
		scope: map[intent.ResourceID]interfaceEnrollment{
			interfaceResource: {index: 4, fields: map[intent.ManagedField]bool{"adminState": true, "mtu": true, "ipv4": true}},
		},
	}
	old := netip.MustParsePrefix("192.0.2.2/24")
	other := netip.MustParsePrefix("198.51.100.1/32")
	newAddress := netip.MustParsePrefix("192.0.2.3/24")
	req := driver.PlanRequest{Target: writer.Target(), Resource: interfaceResource, Change: driver.ChangeUpdate,
		Before: []driver.ObservedField{addressValue(interfaceResource, []netip.Prefix{old, other})},
		After:  []driver.ObservedField{addressValue(interfaceResource, []netip.Prefix{newAddress, other})}}
	ops, err := writer.Plan(t.Context(), req)
	if err != nil || len(ops) != 2 || ops[0].Kind != removeInterfaceIPv4 || ops[1].Kind != addInterfaceIPv4 {
		t.Fatalf("IPv4 update: %+v, %v", ops, err)
	}
	remove, err := writer.prepare(driver.OperationRequest{Target: writer.Target(), Operation: ops[0]})
	if err != nil || !slices.Equal(remove.args, []string{"-4", "address", "del", old.String(), "dev", "lab-left"}) {
		t.Fatalf("removal arguments: %q, %v", remove.args, err)
	}
	add, err := writer.prepare(driver.OperationRequest{Target: writer.Target(), Operation: ops[1]})
	if err != nil || !sameInterfaceValue(remove.after, add.before) || !sameInterfaceValue(add.after, req.After[0]) {
		t.Fatalf("IPv4 operations do not preserve unrelated addresses: %+v, %v", add, err)
	}
	req.Before[0] = addressValue(interfaceResource, []netip.Prefix{old, newAddress})
	if _, err := writer.Plan(t.Context(), req); !errors.Is(err, driver.ErrUnsupportedFeature) {
		t.Fatalf("unsafe IPv4 alias removal: %v", err)
	}
	req.Before[0].State = intent.ObservationUnknown
	if _, err := writer.Plan(t.Context(), req); !errors.Is(err, driver.ErrUnsupportedFeature) {
		t.Fatalf("unknown IPv4 baseline: %v", err)
	}

	for _, test := range []struct {
		kind    string
		payload string
	}{
		{"arbitrary-command", `{"before":1400,"after":1500}`},
		{setInterfaceMTU, `{"before":1400,"after":1500,"command":"bad"}`},
		{setInterfaceMTU, `{"before":1400,"after":1500,"after":1400}`},
		{setInterfaceAdmin, `{"before":"down","after":"up; bad"}`},
		{addInterfaceIPv4, `{"address":"2001:db8::1/64"}`},
		{removeInterfaceIPv4, `{"before":["192.0.2.2/24","192.0.2.3/24"],"address":"192.0.2.2/24"}`},
	} {
		op := driver.NativeOperation{Resource: interfaceResource, Kind: test.kind, Payload: json.RawMessage(test.payload)}
		outcome, err := writer.Execute(t.Context(), driver.OperationRequest{Target: writer.Target(), Operation: op})
		if !errors.Is(err, driver.ErrUnsupportedFeature) || outcome.Outcome != driver.OutcomeNotApplied {
			t.Fatalf("invalid native operation %s: %+v, %v", test.kind, outcome, err)
		}
	}
	capability := writer.Target()
	capability.Capability.Mode = intent.ModeAuthoritative
	if _, err := writer.prepare(driver.OperationRequest{Target: capability, Operation: ops[0]}); !errors.Is(err, discovery.ErrDenied) {
		t.Fatalf("unqualified capability: %v", err)
	}
	delete(writer.scope[interfaceResource].fields, "ipv4")
	if _, err := writer.prepare(driver.OperationRequest{Target: writer.Target(), Operation: ops[0]}); !errors.Is(err, discovery.ErrDenied) {
		t.Fatalf("address write outside enrolled scope: %v", err)
	}
}
