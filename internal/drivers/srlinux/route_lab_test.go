package srlinux

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func TestSRLinuxStaticRouteObservationLab(t *testing.T) {
	dir := os.Getenv("NETSTATE_SRLINUX_LAB_DIR")
	if dir == "" {
		t.Skip("set NETSTATE_SRLINUX_LAB_DIR in the isolated SR Linux lab")
	}
	verifier, auth := labTransport(t, dir)
	device := intent.CanonicalDevice{ID: labDevice, Driver: ID, CredentialRef: auth.CredentialRef}
	inactive, connected, absent := labRoute, labRoute, labRoute
	inactive.Name, connected.Name, absent.Name = "inactive", "connected", "absent"
	prefixes := map[intent.ResourceID]netip.Prefix{
		labRoute: labPrefix, inactive: netip.MustParsePrefix("198.18.31.0/24"),
		connected: netip.MustParsePrefix("203.0.113.0/30"), absent: netip.MustParsePrefix("198.18.32.0/24"),
	}
	request := routeRequest(labRoute, inactive, connected, absent)
	registry, err := driver.NewRegistry(Driver{})
	if err != nil {
		t.Fatal(err)
	}
	enrollments := []discovery.Enrollment{{
		Target: request.Target, Fingerprint: auth.Fingerprint, Scope: request.Scope,
	}}
	opener, err := NewStaticRouteOpener(device, verifier, auth, RouteEnrollment{Prefixes: prefixes, CompleteReadAccess: true})
	if err != nil {
		t.Fatal(err)
	}
	service, err := discovery.New(registry, []intent.CanonicalDevice{device}, enrollments, opener, 25*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	config := string(labFile(t, dir, "readback-routes.txt"))
	groups := string(labFile(t, dir, "readback-groups.txt"))
	rib := string(labFile(t, dir, "readback-rib.txt"))
	const nativeRIB = "/ network-instance default route-table ipv4-unicast route "
	if !strings.Contains(rib, nativeRIB+prefixes[labRoute].String()+" ") ||
		strings.Contains(rib, nativeRIB+prefixes[inactive].String()+" ") ||
		!strings.Contains(rib, nativeRIB+prefixes[connected].String()+" ") ||
		strings.Contains(rib, nativeRIB+prefixes[absent].String()+" ") {
		t.Fatal("independent RIB readback differs from the lab fixture")
	}
	if strings.Contains(config, "static-routes route "+prefixes[connected].String()+" ") ||
		strings.Contains(config, "static-routes route "+prefixes[absent].String()+" ") {
		t.Fatal("expected connected and absent prefixes to lack static configuration")
	}
	gateways := map[intent.ResourceID]string{
		labRoute: nativeRouteGateway(t, config, groups, prefixes[labRoute]),
		inactive: nativeRouteGateway(t, config, groups, prefixes[inactive]),
	}
	observed, err := service.Discover(t.Context(), request)
	if err != nil || len(observed.Fields) != 16 || observed.Complete || observed.Device != labDevice ||
		observed.Fingerprint != auth.Fingerprint || observed.Capability != routeDiscovery {
		t.Fatalf("unexpected route observation: %+v, %v", observed, err)
	}
	for _, field := range observed.Fields {
		state, value := intent.ObservationUnknown, ""
		switch field.Resource {
		case labRoute, inactive:
			switch field.Field {
			case "destination":
				state, value = intent.ObservationPresent, fmt.Sprintf("%q", prefixes[field.Resource].String())
			case "routingContext":
				state, value = intent.ObservationPresent, "null"
			case "nextHop":
				state, value = intent.ObservationPresent, fmt.Sprintf("%q", gateways[field.Resource])
			}
		case connected:
		case absent:
			state = intent.ObservationAbsent
		default:
			t.Errorf("unexpected resource: %+v", field.Resource)
		}
		if field.State != state || string(field.Value) != value {
			t.Errorf("route field differs from native readback: %+v", field)
		}
	}
	unbound := labRoute
	unbound.Name = "unbound"
	if _, err := service.Discover(t.Context(), routeRequest(unbound)); !errors.Is(err, discovery.ErrDenied) {
		t.Fatalf("unbound route read: got %v, want denied", err)
	}

	auth.User = "netstate-mask"
	restricted, err := NewStaticRouteOpener(device, verifier, auth, RouteEnrollment{Prefixes: prefixes})
	if err != nil {
		t.Fatal(err)
	}
	service, err = discovery.New(registry, []intent.CanonicalDevice{device}, enrollments, restricted, 25*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	observed, err = service.Discover(t.Context(), routeRequest(labRoute, connected))
	if err != nil || len(observed.Fields) != 8 || observed.Complete {
		t.Fatalf("unexpected restricted observation: %+v, %v", observed, err)
	}
	for _, field := range observed.Fields {
		if field.State != intent.ObservationUnknown || len(field.Value) != 0 {
			t.Errorf("a route hidden by access rules should remain unknown: %+v", field)
		}
	}
}

func nativeRouteGateway(t *testing.T, config, groups string, prefix netip.Prefix) string {
	t.Helper()
	groupPrefix := "set / network-instance default static-routes route " + prefix.String() + " next-hop-group "
	for line := range strings.SplitSeq(config, "\n") {
		group, found := strings.CutPrefix(line, groupPrefix)
		if !found {
			continue
		}
		hopPrefix := "set / network-instance default next-hop-groups group " + group + " nexthop 0 ip-address "
		for hop := range strings.SplitSeq(groups, "\n") {
			if gateway, found := strings.CutPrefix(hop, hopPrefix); found {
				return gateway
			}
		}
	}
	t.Fatalf("independent readback lacked a next hop for %s", prefix)
	return ""
}
