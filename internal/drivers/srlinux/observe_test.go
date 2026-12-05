package srlinux

import (
	"context"
	"errors"
	"testing"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

var labDevice = intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Scope: "rack", Name: "edge"}}
var labPort = intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Scope: "rack", Name: "uplink"}}

func interfaceRequest(id intent.ResourceID, fields ...intent.ManagedField) driver.ObservationRequest {
	return driver.ObservationRequest{
		Target: driver.Target{Device: labDevice, Capability: interfaceDiscovery},
		Scope:  []intent.ManagedResourceFields{{Device: labDevice, Resource: id, Fields: fields}},
	}
}

type replyFunc func(intent.ResourceID) ([]byte, error)

func (f replyFunc) ReadResource(id intent.ResourceID) ([]byte, error) { return f(id) }

func TestNormalizeSRLinuxInterface(t *testing.T) {
	for _, test := range []struct {
		name      string
		reply     string
		wantAdmin string
		wantIPv4  string
		wantState intent.ObservationState
	}{
		{
			name: "configured",
			reply: `{"adminState":"enable","ipv4":{"admin-state":"enable","address":[
				{"ip-prefix":"203.0.113.1/30"},{"ip-prefix":"198.51.100.1/24"}]}}`,
			wantAdmin: `"up"`, wantIPv4: `{"addresses":["198.51.100.1/24","203.0.113.1/30"]}`,
			wantState: intent.ObservationPresent,
		},
		{
			name: "no address list", reply: `{"adminState":"disable","ipv4":{"admin-state":"enable"}}`,
			wantAdmin: `"down"`, wantState: intent.ObservationUnknown,
		},
		{
			name: "explicit empty list", reply: `{"ipv4":{"admin-state":"enable","address":[]}}`,
			wantState: intent.ObservationAbsent,
		},
		{
			name:      "address options outside the profile",
			reply:     `{"ipv4":{"admin-state":"enable","address":[{"ip-prefix":"203.0.113.1/30","primary":{}}]}}`,
			wantState: intent.ObservationUnknown,
		},
		{
			name: "missing fields", reply: `{}`, wantState: intent.ObservationUnknown,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			reads := 0
			observed, err := (Driver{}).Observe(t.Context(), interfaceRequest(labPort, "adminState", "ipv4", "description"),
				replyFunc(func(id intent.ResourceID) ([]byte, error) {
					reads++
					if id != labPort {
						t.Errorf("unexpected resource: %+v", id)
					}
					return []byte(test.reply), nil
				}))
			if err != nil || len(observed.Fields) != 2 || reads != 1 {
				t.Fatalf("got %+v and %v from %d reads", observed, err, reads)
			}
			admin, ipv4 := observed.Fields[0], observed.Fields[1]
			if string(admin.Value) != test.wantAdmin || ipv4.State != test.wantState || string(ipv4.Value) != test.wantIPv4 {
				t.Fatalf("unexpected observations: %+v", observed.Fields)
			}
		})
	}
}

func TestSRLinuxInvalidIPv4Reply(t *testing.T) {
	for _, reply := range []string{
		`{"ipv4":{"admin-state":"enable","address":[{"ip-prefix":"203.0.113.0/33"}]}}`,
		`{"ipv4":{"admin-state":"enable","address":[{"ip-prefix":"203.0.113.1/30"},{"ip-prefix":"203.0.113.1/24"}]}}`,
		`{"ipv4":{"admin-state":"enable","address":"198.51.100.0/24"}}`,
		`{"adminState":"enable","adminState":"disable"}`,
	} {
		observed, err := (Driver{}).Observe(t.Context(), interfaceRequest(labPort, "ipv4"), replyFunc(func(intent.ResourceID) ([]byte, error) {
			return []byte(reply), nil
		}))
		if !errors.Is(err, discovery.ErrInvalidObservation) || len(observed.Fields) != 0 {
			t.Errorf("got %+v and %v, want invalid observation", observed, err)
		}
	}
}

type getFunc func(*gnmi.GetRequest) (*gnmi.GetResponse, error)

func (f getFunc) Get(_ context.Context, req *gnmi.GetRequest) (*gnmi.GetResponse, error) {
	return f(req)
}

func TestSRLinuxExactPathValidation(t *testing.T) {
	link := keyedElem(interfaceNode, "name", "ethernet-1/1")
	leaf := pathElem("admin-state")
	for _, test := range []struct {
		name  string
		path  []*gnmi.PathElem
		value []byte
		err   error
		want  error
	}{
		{"missing update", nil, nil, nil, nil},
		{"missing path", nil, nil, transport.ErrGNMINotFound, nil},
		{"denied", nil, nil, transport.ErrUnauthorized, discovery.ErrDenied},
		{"timeout", nil, nil, transport.ErrTimeout, context.DeadlineExceeded},
		{"connection failure", nil, nil, transport.ErrConnection, transport.ErrConnection},
		{"wrong port", []*gnmi.PathElem{keyedElem(interfaceNode, "name", "ethernet-1/2"), leaf}, []byte(`"enable"`), nil, discovery.ErrInvalidObservation},
		{"malformed JSON", []*gnmi.PathElem{link, leaf}, []byte(`{"a":1,"a":2}`), nil, discovery.ErrInvalidObservation},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := readExact(t.Context(), getFunc(func(req *gnmi.GetRequest) (*gnmi.GetResponse, error) {
				if len(req.Path) != 1 || req.Path[0].Elem[0].Key["name"] != "ethernet-1/1" ||
					req.Type != gnmi.GetRequest_CONFIG || req.Encoding != gnmi.Encoding_JSON_IETF {
					t.Fatalf("unexpected request: %v", req)
				}
				if test.path == nil {
					return &gnmi.GetResponse{Notification: []*gnmi.Notification{{}}}, test.err
				}
				update := &gnmi.Update{Path: &gnmi.Path{Elem: test.path[1:]},
					Val: &gnmi.TypedValue{Value: &gnmi.TypedValue_JsonIetfVal{JsonIetfVal: test.value}}}
				return &gnmi.GetResponse{Notification: []*gnmi.Notification{{
					Prefix: &gnmi.Path{Elem: test.path[:1]}, Update: []*gnmi.Update{update},
				}}}, nil
			}), gnmi.GetRequest_CONFIG, link, leaf)
			if result != nil || !errors.Is(err, test.want) {
				t.Fatalf("got %s and %v, want %v", result, err, test.want)
			}
		})
	}
}
