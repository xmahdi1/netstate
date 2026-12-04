package intent

import (
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const networkInventory = `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge}
spec:
  driver: example.mock
  interfaces: {desk: Ethernet1, trunk: Ethernet2, wan: Ethernet3, other-wan: Ethernet4}
---
apiVersion: netstate.io/v1alpha1
kind: Segment
metadata: {name: users}
spec:
  l2: {vlanId: 20}
  members: [{name: edge}]
---
apiVersion: netstate.io/v1alpha1
kind: Segment
metadata: {name: voice}
spec:
  l2: {vlanId: 30}
---
apiVersion: netstate.io/v1alpha1
kind: RoutingInstance
metadata: {name: transit}
spec: {device: {name: edge}}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: access}
spec:
  targets: [{device: {name: edge}, interface: desk}]
  switching: {mode: access, accessSegment: {name: users}}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: uplink}
spec:
  targets: [{device: {name: edge}, interface: trunk}]
  switching:
    mode: trunk
    allowedSegments: [{name: voice}, {name: users}]
    nativeSegment: {name: users}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: internet}
spec:
  targets: [{device: {name: edge}, interface: wan}]
  adminState: up
  mtu: 1500
  ipv4:
    routingContext: {name: transit}
    addresses: [192.0.2.1/24, 198.51.100.0/31]
---
apiVersion: netstate.io/v1alpha1
kind: StaticRoute
metadata: {name: default-route}
spec:
  device: {name: edge}
  routingContext: {name: transit}
  destination: 0.0.0.0/0
  nextHop: 192.0.2.2
---
apiVersion: netstate.io/v1alpha1
kind: StaticRoute
metadata: {name: direct-route}
spec:
  device: {name: edge}
  routingContext: {name: transit}
  destination: 203.0.113.0/24
  interface: wan
`

func TestCanonicalNetworkIntent(t *testing.T) {
	result, err := loadInventoryFixture(t, networkInventory)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Interfaces) != 3 || len(result.Segments) != 2 || len(result.RoutingInstances) != 1 || len(result.StaticRoutes) != 2 {
		t.Fatalf("unexpected canonical network intent: %+v", result)
	}
	desk, trunk, wan := result.Interfaces[0], result.Interfaces[1], result.Interfaces[2]
	if desk.Switching == nil || desk.Switching.Mode != SwitchAccess || desk.Switching.AccessSegment == nil || *desk.Switching.AccessSegment != result.Segments[0].ID {
		t.Fatalf("unexpected access mode: %+v", desk.Switching)
	}
	if trunk.Switching == nil || trunk.Switching.Mode != SwitchTrunk || trunk.Switching.NativeSegment == nil ||
		*trunk.Switching.NativeSegment != result.Segments[0].ID || !slices.Equal(trunk.Switching.AllowedSegments, []ResourceID{result.Segments[0].ID, result.Segments[1].ID}) {
		t.Fatalf("unexpected trunk mode: %+v", trunk.Switching)
	}
	if wan.AdminState != AdminUp || wan.MTU != 1500 || wan.IPv4 == nil || wan.IPv4.RoutingContext == nil ||
		*wan.IPv4.RoutingContext != result.RoutingInstances[0].ID || wan.IPv4.Addresses[0] != netip.MustParsePrefix("192.0.2.1/24") {
		t.Fatalf("unexpected routed interface: %+v", wan)
	}
	if result.StaticRoutes[0].Egress != wan.Target || result.StaticRoutes[0].NextHop != netip.MustParseAddr("192.0.2.2") ||
		result.StaticRoutes[1].Egress != wan.Target || result.StaticRoutes[1].NextHop.IsValid() {
		t.Fatalf("unexpected egress: %+v", result.StaticRoutes)
	}
	withReorderedSets := strings.Replace(networkInventory, "[{name: voice}, {name: users}]", "[{name: users}, {name: voice}]", 1)
	withReorderedSets = strings.Replace(withReorderedSets, "[192.0.2.1/24, 198.51.100.0/31]", "[198.51.100.0/31, 192.0.2.1/24]", 1)
	documents := strings.Split(withReorderedSets, "\n---\n")
	slices.Reverse(documents)
	reordered, err := loadInventoryFixture(t, strings.Join(documents, "\n---\n"))
	if err != nil || !reflect.DeepEqual(result, reordered) {
		t.Fatalf("reordering sets or documents changed the canonical result: %v", err)
	}
}

func TestCanonicalNetworkRejectsInvalidIntent(t *testing.T) {
	cases := []struct{ name, old, updated, want string }{
		{"invalid MTU", "mtu: 1500", "mtu: 0", "mtu must be between"},
		{"reserved VLAN", "vlanId: 20", "vlanId: 4095", "vlanId must be between"},
		{"duplicate VLAN", "vlanId: 30", "vlanId: 20", "share VLAN 20"},
		{"missing segment", "accessSegment: {name: users}", "accessSegment: {name: missing}", `unknown segment "missing"`},
		{"L2 and L3", "  switching: {mode: access", "  ipv4: {addresses: [192.0.2.3/24]}\n  switching: {mode: access", "switching and IPv4 addressing are incompatible"},
		{"mixed switching modes", "mode: access, accessSegment: {name: users}", "mode: access, accessSegment: {name: users}, allowedSegments: [{name: voice}]", "access mode requires only"},
		{"unknown switching mode", "mode: access", "mode: hybrid", "unsupported switching mode"},
		{"missing trunk mode", "    nativeSegment: {name: users}\n", "", "requires either nativeSegment"},
		{"untagged segment not allowed", "allowedSegments: [{name: voice}, {name: users}]", "allowedSegments: [{name: voice}]", "nativeSegment must be in allowedSegments"},
		{"duplicate allowed segment", "allowedSegments: [{name: voice}, {name: users}]", "allowedSegments: [{name: users}, {name: users}]", "allowedSegments repeats"},
		{"unexpected L2 field", "    mode: trunk", "    mode: trunk\n    spanningTree: true", `unknown field "spanningTree"`},
		{"broadcast interface address", "192.0.2.1/24", "192.0.2.255/24", "usable IPv4 host address"},
		{"IPv6 interface", "192.0.2.1/24", "2001:db8::1/64", "IPv6 interface addresses are unsupported"},
		{"duplicate IP on interfaces", "targets: [{device: {name: edge}, interface: wan}]", "targets: [{device: {name: edge}, interface: wan}, {device: {name: edge}, interface: other-wan}]", "share IPv4 address"},
		{"unknown routing context", "routingContext: {name: transit}", "routingContext: {name: missing}", `unknown routing context "missing"`},
		{"noncanonical destination", "destination: 0.0.0.0/0", "destination: 203.0.113.1/24", "host bits cleared"},
		{"IPv6 route", "destination: 0.0.0.0/0", "destination: 2001:db8::/32", "IPv6 static routes are unsupported"},
		{"off-link gateway", "nextHop: 192.0.2.2", "nextHop: 203.0.113.1", "directly connected subnet"},
		{"empty gateway", "nextHop: 192.0.2.2", `nextHop: ""`, "nextHop must be a unicast IPv4 address"},
		{"null gateway", "nextHop: 192.0.2.2", "nextHop: null", "explicit null is not supported"},
		{"local gateway", "nextHop: 192.0.2.2", "nextHop: 192.0.2.1", "local interface address"},
		{"broadcast gateway", "nextHop: 192.0.2.2", "nextHop: 192.0.2.255", "directly connected subnet"},
		{"different routing table", "  routingContext: {name: transit}\n  destination: 0.0.0.0/0", "  destination: 0.0.0.0/0", "no routed IPv4 interfaces"},
		{"layer 2 egress", "  interface: wan\n", "  interface: desk\n", "not a routed IPv4 interface"},
		{"duplicate route destination", "destination: 203.0.113.0/24", "destination: 0.0.0.0/0", "share destination"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadInventoryFixture(t, strings.Replace(networkInventory, test.old, test.updated, 1))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestRouteNextHopSelection(t *testing.T) {
	const alternate = `---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: alternate}
spec:
  targets: [{device: {name: edge}, interface: other-wan}]
  ipv4:
    routingContext: {name: transit}
    addresses: [192.0.2.3/25]
`
	result, err := loadInventoryFixture(t, networkInventory+alternate)
	if err != nil || result.StaticRoutes[0].Egress.Interface.Name != "other-wan" {
		t.Fatalf("got %v with routes %+v, want longest-prefix egress", err, result.StaticRoutes)
	}
	specificBroadcast := strings.Replace(networkInventory, "nextHop: 192.0.2.2", "nextHop: 192.0.2.127", 1) + alternate
	if _, err := loadInventoryFixture(t, specificBroadcast); err == nil || !strings.Contains(err.Error(), "usable host") {
		t.Fatalf("got %v, want broadcast in most-specific subnet rejected", err)
	}
	ambiguous := networkInventory + strings.Replace(alternate, "192.0.2.3/25", "192.0.2.3/24", 1)
	if _, err := loadInventoryFixture(t, ambiguous); err == nil || !strings.Contains(err.Error(), "multiple equally specific interfaces") {
		t.Fatalf("got %v, want ambiguous next-hop diagnostic", err)
	}
	explicit := strings.Replace(ambiguous, "nextHop: 192.0.2.2", "nextHop: 192.0.2.2\n  interface: wan", 1)
	result, err = loadInventoryFixture(t, explicit)
	if err != nil || result.StaticRoutes[0].Egress.Interface.Name != "wan" {
		t.Fatalf("got %v with routes %+v, want explicit egress", err, result.StaticRoutes)
	}
	pointToPoint := strings.Replace(networkInventory, "nextHop: 192.0.2.2", "nextHop: 198.51.100.1", 1)
	if _, err := loadInventoryFixture(t, pointToPoint); err != nil {
		t.Fatalf("/31 peer was rejected: %v", err)
	}
}
