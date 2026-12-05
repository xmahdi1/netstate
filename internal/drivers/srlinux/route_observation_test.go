package srlinux

import (
	"encoding/json"
	"errors"
	"net/netip"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

var labRoute = intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.StaticRouteKind, Scope: "rack", Name: "remote"}}
var labPrefix = netip.MustParsePrefix("198.18.30.0/24")

func routeRequest(ids ...intent.ResourceID) driver.ObservationRequest {
	request := driver.ObservationRequest{Target: driver.Target{Device: labDevice, Capability: routeDiscovery}}
	for _, id := range ids {
		request.Scope = append(request.Scope, intent.ManagedResourceFields{
			Device: labDevice, Resource: id, Fields: []intent.ManagedField{"destination", "egress", "nextHop", "routingContext"},
		})
	}
	return request
}

func TestNormalizeSRLinuxStaticRoute(t *testing.T) {
	request := routeRequest(labRoute)
	reads := 0
	client := getFunc(func(req *gnmi.GetRequest) (*gnmi.GetResponse, error) {
		reads++
		path := req.Path[0]
		if len(req.Path) != 1 || req.Type != gnmi.GetRequest_CONFIG || req.Encoding != gnmi.Encoding_JSON_IETF ||
			path.Elem[0].Key["name"] != "default" {
			t.Fatalf("unexpected native request: %v", req)
		}
		switch reads {
		case 1:
			if path.Elem[2].Key["prefix"] != labPrefix.String() {
				t.Fatalf("unexpected route path: %v", path)
			}
			return testNativeReply(path, `{"admin-state":"enable","next-hop-group":"lab-routed"}`), nil
		case 2:
			if path.Elem[2].Key["name"] != "lab-routed" {
				t.Fatalf("unexpected next-hop path: %v", path)
			}
			return testNativeReply(path, `{"admin-state":"enable","nexthop":[{"index":0,"ip-address":"203.0.113.2","resolve":false}]}`), nil
		default:
			t.Fatalf("unexpected native request: %v", req)
			return nil, nil
		}
	})
	data, err := readRoute(t.Context(), client, labPrefix, request.Scope[0].Fields, true)
	if err != nil || reads != 2 || data.State != intent.ObservationPresent {
		t.Fatalf("unexpected read result: %+v, %d reads, %v", data, reads, err)
	}
	observed, err := (Driver{}).Observe(t.Context(), request, replyFunc(func(id intent.ResourceID) ([]byte, error) {
		if id != labRoute {
			t.Errorf("unexpected resource: %+v", id)
		}
		return json.Marshal(data)
	}))
	if err != nil || len(observed.Fields) != 4 {
		t.Fatalf("got %+v and %v", observed, err)
	}
	want := map[intent.ManagedField]string{
		"destination": `"198.18.30.0/24"`, "nextHop": `"203.0.113.2"`, "routingContext": "null",
	}
	for _, field := range observed.Fields {
		state := intent.ObservationPresent
		if field.Field == "egress" {
			state = intent.ObservationUnknown
		}
		if field.State != state || string(field.Value) != want[field.Field] {
			t.Errorf("unexpected route field: %+v", field)
		}
	}
}

func TestSRLinuxRouteEmptyAndFilteredReplies(t *testing.T) {
	for _, test := range []struct {
		name      string
		fullView  bool
		config    string
		rib       string
		ribErr    error
		state     intent.ObservationState
		wantErr   error
		wantReads int
	}{
		{name: "both exact queries found nothing", fullView: true, state: intent.ObservationAbsent, wantReads: 2},
		{name: "coverage unverified", state: intent.ObservationUnknown, wantReads: 1},
		{name: "configuration filtered to an empty object", fullView: true, config: "{}", state: intent.ObservationUnknown, wantReads: 1},
		{name: "RIB only", fullView: true, rib: `{"route":[{"ipv4-prefix":"198.18.30.0/24"}]}`, state: intent.ObservationUnknown, wantReads: 2},
		{name: "RIB missing data", fullView: true, ribErr: transport.ErrGNMINotFound, state: intent.ObservationUnknown, wantReads: 2},
		{name: "RIB contains unrelated data", fullView: true, rib: `{"route":[{"ipv4-prefix":"192.0.2.0/24"}]}`,
			state: intent.ObservationUnknown, wantErr: discovery.ErrInvalidObservation, wantReads: 2},
		{name: "RIB failed", fullView: true, ribErr: transport.ErrConnection, state: intent.ObservationUnknown,
			wantErr: transport.ErrConnection, wantReads: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			reads := 0
			client := getFunc(func(req *gnmi.GetRequest) (*gnmi.GetResponse, error) {
				reads++
				path := req.Path[0]
				if reads == 1 {
					return testNativeReply(path, test.config), nil
				}
				if req.Type != gnmi.GetRequest_STATE || path.Elem[3].Key["ipv4-prefix"] != labPrefix.String() {
					t.Fatalf("unexpected RIB path: %v", req)
				}
				return testNativeReply(&gnmi.Path{Elem: path.Elem[:3]}, test.rib), test.ribErr
			})
			result, err := readRoute(t.Context(), client, labPrefix, []intent.ManagedField{"nextHop"}, test.fullView)
			if !errors.Is(err, test.wantErr) || result.State != test.state || reads != test.wantReads {
				t.Fatalf("unexpected route result: %+v, %v, %d reads", result, err, reads)
			}
		})
	}
}

func TestSRLinuxRouteDoesNotFollowUnsupportedNextHop(t *testing.T) {
	t.Run("bad group name", func(t *testing.T) {
		route, group, err := decodeStaticRoute([]byte(`{"admin-state":"enable","next-hop-group":"*"}`), labPrefix)
		if err != nil || route.State != intent.ObservationPresent || group != "" {
			t.Fatalf("unknown group should preserve the configured route: %+v, %q, %v", route, group, err)
		}
	})
	t.Run("group mismatch", func(t *testing.T) {
		_, err := decodeNextHop([]byte(`{"name":"other","admin-state":"enable"}`), "lab-routed")
		if !errors.Is(err, discovery.ErrInvalidObservation) {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	t.Run("incomplete group", func(t *testing.T) {
		hop, err := decodeNextHop([]byte(`{"admin-state":"enable","nexthop":[{"index":0,"ip-address":"203.0.113.2"}]}`), "lab-routed")
		if err != nil || hop.IsValid() {
			t.Fatalf("missing resolve flag should leave gateway unknown: %v, %v", hop, err)
		}
	})
}

func testNativeReply(path *gnmi.Path, value string) *gnmi.GetResponse {
	notice := &gnmi.Notification{Timestamp: 1}
	if value != "" {
		notice.Update = []*gnmi.Update{{
			Path: path, Val: &gnmi.TypedValue{Value: &gnmi.TypedValue_JsonIetfVal{JsonIetfVal: []byte(value)}},
		}}
	}
	return &gnmi.GetResponse{Notification: []*gnmi.Notification{notice}}
}
