package linuxfrr

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var staticRouteID = intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.StaticRouteKind, Scope: "rack", Name: "remote"}}
var staticRoutePrefix = netip.MustParsePrefix("198.51.100.0/24")
var staticRouteBinding = intent.InterfaceBinding{Name: "uplink", Native: "transit"}

const configuredRoute = `{
  "frr-routing:routing": {
    "control-plane-protocols": {
      "control-plane-protocol": [{
        "type":"frr-staticd:staticd","name":"staticd","vrf":"default",
        "frr-staticd:staticd":{"route-list":[{
          "prefix":"198.51.100.0/24","src-prefix":"::/0","afi-safi":"frr-routing:ipv4-unicast",
          "path-list":[{
            "table-id":0,"distance":1,"tag":0,
            "frr-nexthops":{"nexthop":[{
              "nh-type":"ip4-ifindex","vrf":"default","gateway":"203.0.113.2","interface":"transit","bh-type":"null","onlink":false
            }]}
          }]
        }]}
      }]
    }
  }
}`

func routeRequest(ids ...intent.ResourceID) driver.ObservationRequest {
	request := driver.ObservationRequest{Target: driver.Target{Device: interfaceDevice, Capability: routeDiscovery}}
	for _, id := range ids {
		request.Scope = append(request.Scope, intent.ManagedResourceFields{
			Device: interfaceDevice, Resource: id, Fields: []intent.ManagedField{"destination", "egress", "nextHop", "routingContext"},
		})
	}
	return request
}

func TestNormalizeFRRStaticRoute(t *testing.T) {
	bindings := map[intent.NativeInterface]intent.InterfaceBinding{"transit": staticRouteBinding}
	reading, empty, err := decodeConfiguredRoute([]byte(configuredRoute), staticRoutePrefix, bindings)
	if err != nil || empty || reading.State != intent.ObservationPresent {
		t.Fatalf("unexpected configured route: %+v, empty=%t, %v", reading, empty, err)
	}
	request := routeRequest(staticRouteID)
	result, err := (Driver{}).Observe(t.Context(), request, replyFunc(func(id intent.ResourceID) ([]byte, error) {
		if id != staticRouteID {
			t.Fatalf("unexpected route resource: %v", id)
		}
		return json.Marshal(reading)
	}))
	if err != nil || len(result.Fields) != 4 {
		t.Fatalf("unexpected route observation: %+v, %v", result, err)
	}
	egress, err := json.Marshal(intent.CanonicalEndpoint{Device: interfaceDevice, Interface: staticRouteBinding})
	if err != nil {
		t.Fatal(err)
	}
	want := map[intent.ManagedField]string{
		"destination": `"198.51.100.0/24"`, "nextHop": `"203.0.113.2"`, "egress": string(egress), "routingContext": "null",
	}
	for _, field := range result.Fields {
		if field.State != intent.ObservationPresent || string(field.Value) != want[field.Field] {
			t.Errorf("unexpected field: %+v", field)
		}
	}
	reading, _, err = decodeConfiguredRoute([]byte(configuredRoute), staticRoutePrefix, nil)
	if err != nil || reading.State != intent.ObservationPresent || reading.Egress != nil {
		t.Fatalf("unexpected route without interface binding: %+v, %v", reading, err)
	}
	field, err := reading.field(interfaceDevice, staticRouteID, "egress")
	if err != nil || field.State != intent.ObservationUnknown {
		t.Fatalf("unbound egress was treated as known: %+v, %v", field, err)
	}
}

func TestFRRRouteUnknownAndMalformedConfig(t *testing.T) {
	for _, test := range []struct {
		name  string
		reply string
		empty bool
		err   error
	}{
		{"empty query", "{}", true, nil},
		{"incomplete", `{"frr-routing:routing":{}}`, false, nil},
		{"missing next hop", strings.Replace(configuredRoute, `"gateway":"203.0.113.2",`, "", 1), false, nil},
		{"unsupported distance", strings.Replace(configuredRoute, `"distance":1`, `"distance":3`, 1), false, nil},
		{"unsupported next hop option", strings.Replace(configuredRoute, `"onlink":false`, `"onlink":false,"bfd-monitoring":{}`, 1), false, nil},
		{"malformed gateway", strings.Replace(configuredRoute, "203.0.113.2", "invalid", 1), false, discovery.ErrInvalidObservation},
		{"different prefix", strings.Replace(configuredRoute, "198.51.100.0/24", "192.0.2.0/24", 1), false, discovery.ErrInvalidObservation},
		{"duplicate keys", `{"frr-routing:routing":{},"frr-routing:routing":{}}`, false, discovery.ErrInvalidObservation},
		{"missing object", "null", false, discovery.ErrInvalidObservation},
	} {
		t.Run(test.name, func(t *testing.T) {
			observed, empty, err := decodeConfiguredRoute([]byte(test.reply), staticRoutePrefix, nil)
			if empty != test.empty || !errors.Is(err, test.err) || observed.State != intent.ObservationUnknown {
				t.Fatalf("got %+v, empty=%t, %v", observed, empty, err)
			}
		})
	}
}

func TestFRRRouteRIBOnlyAndConfirmedAbsence(t *testing.T) {
	for _, test := range []struct {
		reply  string
		status byte
		state  intent.ObservationState
		err    error
	}{
		{"{}", 1, intent.ObservationAbsent, nil},
		{"{}", 0, intent.ObservationUnknown, nil},
		{`{"198.51.100.0/24":[{"protocol":"rip"}]}`, 0, intent.ObservationUnknown, nil},
		{`{"192.0.2.0/24":[{"protocol":"static"}]}`, 0, intent.ObservationUnknown, discovery.ErrInvalidObservation},
		{"{}", 2, intent.ObservationUnknown, discovery.ErrReadFailed},
		{"", 1, intent.ObservationUnknown, discovery.ErrInvalidObservation},
	} {
		state, err := routeInRIB([]byte(test.reply), staticRoutePrefix, test.status)
		if state != test.state || !errors.Is(err, test.err) {
			t.Errorf("reply %q status %d: got state %v, %v", test.reply, test.status, state, err)
		}
	}
}
