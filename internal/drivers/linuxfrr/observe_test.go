package linuxfrr

import (
	"context"
	"errors"
	"testing"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var interfaceDevice = intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Scope: "rack", Name: "edge"}}
var interfaceResource = intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Scope: "rack", Name: "uplink"}}

func observationRequest(fields ...intent.ManagedField) driver.ObservationRequest {
	return driver.ObservationRequest{
		Target: driver.Target{Device: interfaceDevice, Capability: interfaceDiscovery},
		Scope:  []intent.ManagedResourceFields{{Device: interfaceDevice, Resource: interfaceResource, Fields: fields}},
	}
}

type replyFunc func(intent.ResourceID) ([]byte, error)

func (f replyFunc) ReadResource(id intent.ResourceID) ([]byte, error) { return f(id) }

func TestNormalizeInterfaceObservation(t *testing.T) {
	for _, test := range []struct {
		name      string
		reply     string
		ipv4State intent.ObservationState
		wantIPv4  string
		wantAdmin string
		wantMTU   string
	}{
		{
			name: "configured addresses and admin flag",
			reply: `[{"ifindex":3,"ifname":"lab-left","flags":["UP","NO-CARRIER"],"mtu":1400,"operstate":"DOWN","addr_info":[
			{"family":"inet","local":"198.51.100.3","prefixlen":32},
			{"family":"inet6","local":"fe80::1","prefixlen":64},
			{"family":"inet","local":"192.0.2.2","prefixlen":24}]}]`,
			ipv4State: intent.ObservationPresent,
			wantIPv4:  `{"addresses":["192.0.2.2/24","198.51.100.3/32"]}`,
			wantAdmin: `"up"`, wantMTU: "1400",
		},
		{
			name:      "explicit empty address list",
			reply:     `[{"ifindex":3,"ifname":"lab-left","flags":[],"mtu":1500,"addr_info":[]}]`,
			ipv4State: intent.ObservationAbsent, wantAdmin: `"down"`, wantMTU: "1500",
		},
		{
			name:      "missing fields",
			reply:     `[{"ifindex":3,"ifname":"lab-left"}]`,
			ipv4State: intent.ObservationUnknown,
		},
		{
			name:      "nondefault routing context",
			reply:     `[{"ifindex":3,"ifname":"lab-left","master":"vrf-blue","addr_info":[]}]`,
			ipv4State: intent.ObservationUnknown,
		},
		{
			name:      "dynamic address is outside the static slice",
			reply:     `[{"ifindex":3,"ifname":"lab-left","addr_info":[{"family":"inet","local":"192.0.2.2","prefixlen":24,"dynamic":true}]}]`,
			ipv4State: intent.ObservationUnknown,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := observationRequest("adminState", "mtu", "ipv4", "description")
			calls := 0
			observed, err := (Driver{}).Observe(t.Context(), request, replyFunc(func(id intent.ResourceID) ([]byte, error) {
				calls++
				if id != interfaceResource {
					t.Errorf("read unexpected resource: %+v", id)
				}
				return []byte(test.reply), nil
			}))
			if err != nil || len(observed.Fields) != 3 || calls != 1 {
				t.Fatalf("got %+v and %v from %d reads", observed, err, calls)
			}
			admin, mtu, ipv4 := observed.Fields[0], observed.Fields[1], observed.Fields[2]
			if string(admin.Value) != test.wantAdmin || string(mtu.Value) != test.wantMTU ||
				ipv4.State != test.ipv4State || string(ipv4.Value) != test.wantIPv4 {
				t.Fatalf("unexpected observations: %+v", observed.Fields)
			}
		})
	}
}

func TestMalformedAndFailedInterfaceReads(t *testing.T) {
	for _, reply := range []string{
		`[]`,
		`[{"ifindex":3,"ifname":"lab-left","ifname":"other"}]`,
		`[{"ifindex":3,"ifname":"lab-left","addr_info":[{"family":"inet","local":"192.0.2.2","prefixlen":33}]}]`,
		`[{"ifindex":3,"ifname":"lab-left","addr_info":[{"family":"inet","local":"malformed","prefixlen":24}]}]`,
	} {
		observed, err := (Driver{}).Observe(t.Context(), observationRequest("ipv4"), replyFunc(func(intent.ResourceID) ([]byte, error) {
			return []byte(reply), nil
		}))
		if !errors.Is(err, discovery.ErrInvalidObservation) || len(observed.Fields) != 0 {
			t.Errorf("got %+v and %v, want malformed observation", observed, err)
		}
	}
	observed, err := (Driver{}).Observe(t.Context(), observationRequest("ipv4"), replyFunc(func(intent.ResourceID) ([]byte, error) {
		return nil, discovery.ErrReadFailed
	}))
	if !errors.Is(err, discovery.ErrReadFailed) || len(observed.Fields) != 0 {
		t.Fatalf("got %+v and %v, want failed read", observed, err)
	}
}

func TestUnsupportedAndCanceledObservationAvoidRead(t *testing.T) {
	read := replyFunc(func(intent.ResourceID) ([]byte, error) {
		t.Fatal("attempted an unqualified read")
		return nil, nil
	})
	request := observationRequest("ipv4")
	request.Target.Capability.Feature = driver.FeatureStaticRoute
	if _, err := (Driver{}).Observe(t.Context(), request, read); !errors.Is(err, driver.ErrUnsupportedFeature) {
		t.Fatalf("got %v, want unsupported feature", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (Driver{}).Observe(ctx, observationRequest("ipv4"), read); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
	}
}
