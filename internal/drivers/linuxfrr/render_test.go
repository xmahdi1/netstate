package linuxfrr_test

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/driver/conformance"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/intent"
)

func renderFixture() driver.RenderRequest {
	device := intent.ResourceID{Workspace: "open-lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "router-a"}}
	egress := intent.CanonicalEndpoint{
		Device: device, Interface: intent.InterfaceBinding{Name: "transit", Native: "transit"},
	}
	return driver.RenderRequest{
		Device:  device,
		Profile: driver.Profile{Platform: linuxfrr.Platform, OSRelease: linuxfrr.Release, Transport: driver.TransportOffline},
		Mode:    intent.ModeScoped,
		Intent: driver.DeviceIntent{
			Interfaces: []intent.CanonicalInterface{{
				Target: egress, AdminState: intent.AdminUp, MTU: 1400,
				IPv4: &intent.CanonicalIPv4{Addresses: []netip.Prefix{netip.MustParsePrefix("203.0.113.1/30")}},
			}},
			StaticRoutes: []intent.CanonicalStaticRoute{{
				ID:          intent.ResourceID{Workspace: "open-lab", ResourceRef: intent.ResourceRef{Kind: intent.StaticRouteKind, Name: "client-b"}},
				Destination: netip.MustParsePrefix("198.51.100.0/24"),
				NextHop:     netip.MustParseAddr("203.0.113.2"),
				Egress:      egress,
			}},
		},
	}
}

func TestLinuxFRRRenderContract(t *testing.T) {
	unsupported := renderFixture()
	unsupported.Intent.StaticRoutes[0].NextHop = netip.Addr{}
	conformance.CheckRender(t, linuxfrr.Driver{}, conformance.RenderFixture{
		Request: renderFixture(), Unsupported: unsupported,
		WantText: "# iproute2 batch\n" +
			"link set dev transit up\n" +
			"link set dev transit mtu 1400\n" +
			"address add 203.0.113.1/30 dev transit\n" +
			"# FRRouting configuration\n" +
			"ip route 198.51.100.0/24 203.0.113.2 transit\n",
	})
}

func TestUnsupportedRequestsProduceNoPartialPreview(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*driver.RenderRequest)
	}{
		{"different release", func(r *driver.RenderRequest) { r.Profile.OSRelease = "10.5" }},
		{"authoritative mode", func(r *driver.RenderRequest) { r.Mode = intent.ModeAuthoritative }},
		{"VLAN", func(r *driver.RenderRequest) { r.Intent.Segments = []intent.CanonicalSegment{{}} }},
		{"description", func(r *driver.RenderRequest) {
			description := "transit link"
			r.Intent.Interfaces[0].Description = &description
		}},
		{"unsafe interface name", func(r *driver.RenderRequest) {
			r.Intent.StaticRoutes[0].Egress.Interface.Native = "transit\nextra"
		}},
		{"overlong interface name", func(r *driver.RenderRequest) {
			r.Intent.Interfaces[0].Target.Interface.Native = "sixteen-byte-dev"
		}},
		{"non-default routing context", func(r *driver.RenderRequest) {
			r.Intent.StaticRoutes[0].RoutingContext = &intent.ResourceID{}
		}},
		{"IPv6", func(r *driver.RenderRequest) {
			r.Intent.Interfaces[0].IPv4.Addresses = []netip.Prefix{netip.MustParsePrefix("2001:db8::1/64")}
		}},
		{"other device", func(r *driver.RenderRequest) {
			r.Intent.StaticRoutes[0].Egress.Device.Name = "router-b"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := renderFixture()
			test.change(&request)
			preview, err := (linuxfrr.Driver{}).Render(t.Context(), request)
			if preview.Text != "" || !errors.Is(err, driver.ErrUnsupportedFeature) {
				t.Fatalf("got %q and %v, want an unsupported feature error without output", preview.Text, err)
			}
		})
	}
}

func TestLinuxFRRDeclaresOnlyScopedRenderAndDiscovery(t *testing.T) {
	caps := (linuxfrr.Driver{}).Capabilities()
	render, discover := 0, 0
	for _, entry := range caps.Entries {
		switch {
		case entry.Operation == driver.OperationRender && entry.Transport == driver.TransportOffline && entry.Mode == intent.ModeScoped:
			render++
		case entry.Operation == driver.OperationDiscover && entry.Mode == intent.ModeScoped &&
			(entry.Transport == "local-iproute2" && entry.Feature == driver.FeatureInterface ||
				entry.Transport == "local-frr-vty" && entry.Feature == driver.FeatureStaticRoute):
			discover++
		default:
			t.Errorf("unexpected capability: %+v", entry)
		}
	}
	if render != 2 || discover != 2 {
		t.Fatalf("got %d render and %d discovery entries", render, discover)
	}
}
