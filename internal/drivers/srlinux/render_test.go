package srlinux_test

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/driver/conformance"
	"github.com/xmahdi1/netstate/internal/drivers/srlinux"
	"github.com/xmahdi1/netstate/internal/intent"
)

func renderFixture() driver.RenderRequest {
	device := intent.ResourceID{Workspace: "srlinux-lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "router"}}
	egress := intent.CanonicalEndpoint{
		Device: device, Interface: intent.InterfaceBinding{Name: "transit", Native: "ethernet-1/1"},
	}
	return driver.RenderRequest{
		Device:  device,
		Profile: driver.Profile{Platform: srlinux.Platform, OSRelease: srlinux.Release, Transport: driver.TransportOffline},
		Mode:    intent.ModeScoped,
		Intent: driver.DeviceIntent{
			Interfaces: []intent.CanonicalInterface{{
				Target: egress, AdminState: intent.AdminUp,
				IPv4: &intent.CanonicalIPv4{Addresses: []netip.Prefix{netip.MustParsePrefix("203.0.113.1/30")}},
			}},
			StaticRoutes: []intent.CanonicalStaticRoute{{
				ID:          intent.ResourceID{Workspace: "srlinux-lab", ResourceRef: intent.ResourceRef{Kind: intent.StaticRouteKind, Name: "remote"}},
				Destination: netip.MustParsePrefix("198.51.100.0/24"),
				NextHop:     netip.MustParseAddr("203.0.113.2"),
				Egress:      egress,
			}},
		},
	}
}

func TestSRLinuxRenderContract(t *testing.T) {
	unsupported := renderFixture()
	unsupported.Intent.StaticRoutes[0].NextHop = netip.Addr{}
	conformance.CheckRender(t, srlinux.Driver{}, conformance.RenderFixture{
		Request: renderFixture(), Unsupported: unsupported,
		WantText: `set / interface ethernet-1/1 admin-state enable
set / interface ethernet-1/1 subinterface 0 admin-state enable
set / interface ethernet-1/1 subinterface 0 type routed
set / interface ethernet-1/1 subinterface 0 ipv4 admin-state enable
set / interface ethernet-1/1 subinterface 0 ipv4 address 203.0.113.1/30
set / network-instance default interface ethernet-1/1.0
set / network-instance default next-hop-groups group netstate-v4-198-51-100-0-24 admin-state enable
set / network-instance default next-hop-groups group netstate-v4-198-51-100-0-24 nexthop 0 ip-address 203.0.113.2
set / network-instance default next-hop-groups group netstate-v4-198-51-100-0-24 nexthop 0 resolve false
set / network-instance default static-routes route 198.51.100.0/24 admin-state enable
set / network-instance default static-routes route 198.51.100.0/24 next-hop-group netstate-v4-198-51-100-0-24
`,
	})
}

func TestUnsupportedRequestsProduceNoPartialPreview(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*driver.RenderRequest)
	}{
		{"different release", func(r *driver.RenderRequest) { r.Profile.OSRelease = "25.10" }},
		{"authoritative mode", func(r *driver.RenderRequest) { r.Mode = intent.ModeAuthoritative }},
		{"MTU", func(r *driver.RenderRequest) { r.Intent.Interfaces[0].MTU = 1400 }},
		{"VLAN", func(r *driver.RenderRequest) { r.Intent.Segments = []intent.CanonicalSegment{{}} }},
		{"management port", func(r *driver.RenderRequest) { r.Intent.Interfaces[0].Target.Interface.Native = "mgmt0" }},
		{"breakout port", func(r *driver.RenderRequest) { r.Intent.Interfaces[0].Target.Interface.Native = "ethernet-1/1/1" }},
		{"invalid port token", func(r *driver.RenderRequest) { r.Intent.Interfaces[0].Target.Interface.Native = "ethernet-1/1\nextra" }},
		{"non-default routing context", func(r *driver.RenderRequest) {
			r.Intent.StaticRoutes[0].RoutingContext = &intent.ResourceID{}
		}},
		{"IPv6", func(r *driver.RenderRequest) {
			r.Intent.Interfaces[0].IPv4.Addresses = []netip.Prefix{netip.MustParsePrefix("2001:db8::1/64")}
		}},
		{"other device", func(r *driver.RenderRequest) {
			r.Intent.StaticRoutes[0].Egress.Device.Name = "other"
		}},
		{"ambiguous next hop", func(r *driver.RenderRequest) {
			r.Intent.Interfaces[0].IPv4.Addresses[0] = netip.MustParsePrefix("203.0.113.1/29")
			addConnectedInterface(r, "203.0.113.3/29")
		}},
		{"next hop prefers a different egress", func(r *driver.RenderRequest) {
			addConnectedInterface(r, "203.0.113.3/31")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := renderFixture()
			test.change(&request)
			preview, err := (srlinux.Driver{}).Render(t.Context(), request)
			if preview.Text != "" || !errors.Is(err, driver.ErrUnsupportedFeature) {
				t.Fatalf("got %q and %v, want an unsupported feature error without output", preview.Text, err)
			}
		})
	}
}

func addConnectedInterface(request *driver.RenderRequest, prefix string) {
	request.Intent.Interfaces = append(request.Intent.Interfaces, intent.CanonicalInterface{
		Target: intent.CanonicalEndpoint{
			Device: request.Device, Interface: intent.InterfaceBinding{Name: "other", Native: "ethernet-1/2"},
		},
		IPv4: &intent.CanonicalIPv4{Addresses: []netip.Prefix{netip.MustParsePrefix(prefix)}},
	})
}
