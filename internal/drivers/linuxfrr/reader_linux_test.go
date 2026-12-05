package linuxfrr

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func TestLinuxInterfaceObservationLab(t *testing.T) {
	if os.Getenv("NETSTATE_LINUX_INTERFACE_LAB") != "1" {
		t.Skip("set NETSTATE_LINUX_INTERFACE_LAB=1 to run the isolated namespace lab")
	}
	parent, err := NamespaceFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "unshare", "--net", "--", executable, "-test.run=^TestLinuxInterfaceObservationLabChild$", "-test.v")
	cmd.Env = append(os.Environ(), "NETSTATE_LINUX_INTERFACE_LAB_PARENT="+parent)
	reply, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated namespace lab: %v\n%s", err, reply)
	}
	t.Logf("%s", reply)
}

func TestLinuxInterfaceObservationLabChild(t *testing.T) {
	parent := os.Getenv("NETSTATE_LINUX_INTERFACE_LAB_PARENT")
	if os.Getenv("NETSTATE_LINUX_INTERFACE_LAB") != "1" || parent == "" {
		t.Skip("requires the isolated namespace lab")
	}
	fingerprint, err := NamespaceFingerprint()
	if err != nil || parent == fingerprint {
		t.Fatalf("could not verify a separate network namespace: %v", err)
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != 1 || links[0].Name != "lo" {
		t.Fatalf("expected a fresh network namespace, got %v and %v", links, err)
	}
	ipPath, err := exec.LookPath("ip")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(t.Context(), ipPath, args...).CombinedOutput(); err != nil {
			t.Fatalf("ip %v: %v: %s", args, err, output)
		}
	}
	run("link", "add", "lab-left", "type", "veth", "peer", "name", "lab-right")
	device := intent.CanonicalDevice{
		ID: interfaceDevice, Driver: ID,
		Interfaces: []intent.InterfaceBinding{{Name: interfaceResource.Name, Native: "lab-left"}},
	}
	registry, err := driver.NewRegistry(Driver{})
	if err != nil {
		t.Fatal(err)
	}
	enrollment := observationRequest("adminState", "mtu", "ipv4", "description")
	opener, err := NewLocalInterfaceOpener(device, fingerprint, ipPath)
	if err != nil {
		t.Fatal(err)
	}
	service, err := discovery.New(registry, []intent.CanonicalDevice{device}, []discovery.Enrollment{{
		Target: enrollment.Target, Fingerprint: fingerprint, Scope: enrollment.Scope,
	}}, opener, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	verifyLabInterface(t, service, fingerprint, intent.AdminDown, nil)
	run("link", "set", "dev", "lab-left", "mtu", "1400", "up")
	run("address", "add", "198.51.100.3/32", "dev", "lab-left")
	run("address", "add", "192.0.2.2/24", "dev", "lab-left")
	verifyLabInterface(t, service, fingerprint, intent.AdminUp, []netip.Prefix{
		netip.MustParsePrefix("192.0.2.2/24"), netip.MustParsePrefix("198.51.100.3/32"),
	})
	observed, err := service.Discover(t.Context(), enrollment)
	if err != nil || observed.Complete || len(observed.Fields) != 4 ||
		observed.Fields[1].Field != "description" || observed.Fields[1].State != intent.ObservationUnknown {
		t.Fatalf("unsupported field should make observation incomplete: %+v, %v", observed, err)
	}

	unbound := observationRequest("ipv4")
	unbound.Scope[0].Resource.Name = "peer"
	if _, err := service.Discover(t.Context(), unbound); !errors.Is(err, discovery.ErrDenied) {
		t.Fatalf("unbound interface read: got %v, want denied", err)
	}
	wrongNamespace, err := NewLocalInterfaceOpener(device, parent, filepath.Join(t.TempDir(), "no-ip"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongNamespace.OpenReadOnly(t.Context(), enrollment.Target); !errors.Is(err, discovery.ErrIdentityMismatch) {
		t.Fatalf("wrong namespace read: got %v, want identity mismatch before starting ip", err)
	}
	run("link", "del", "dev", "lab-left")
	observed, err = service.Discover(t.Context(), observationRequest("ipv4"))
	if !errors.Is(err, discovery.ErrReadFailed) || len(observed.Fields) != 0 {
		t.Fatalf("missing link should produce a failed read: %+v, %v", observed, err)
	}
}

func verifyLabInterface(t *testing.T, service *discovery.Service, fingerprint string, admin intent.AdminState, addresses []netip.Prefix) {
	t.Helper()
	link, err := net.InterfaceByName("lab-left")
	if err != nil {
		t.Fatal(err)
	}
	native, err := link.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	var nativeIPv4 []netip.Prefix
	for _, address := range native {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil {
			t.Fatal(err)
		}
		if prefix.Addr().Is4() {
			nativeIPv4 = append(nativeIPv4, prefix)
		}
	}
	if (link.Flags&net.FlagUp != 0) != (admin == intent.AdminUp) || len(nativeIPv4) != len(addresses) {
		t.Fatalf("unexpected native state: %v, %v", link, nativeIPv4)
	}
	for _, address := range addresses {
		if !slices.Contains(nativeIPv4, address) {
			t.Fatalf("native state %v lacks %v", nativeIPv4, address)
		}
	}

	observed, err := service.Discover(t.Context(), observationRequest("adminState", "mtu", "ipv4"))
	if err != nil || !observed.Complete || observed.Device != interfaceDevice || observed.Fingerprint != fingerprint ||
		observed.Capability != interfaceDiscovery || len(observed.Fields) != 3 {
		t.Fatalf("unexpected observation: %+v, %v", observed, err)
	}
	want := map[intent.ManagedField]any{"adminState": admin, "mtu": link.MTU}
	ipv4 := observed.Fields[1]
	if ipv4.Field != "ipv4" {
		t.Fatalf("expected IPv4 observation, got %+v", ipv4)
	}
	if len(addresses) == 0 {
		if ipv4.State != intent.ObservationAbsent || len(ipv4.Value) != 0 {
			t.Fatalf("expected confirmed IPv4 absence, got %+v", ipv4)
		}
	} else {
		want["ipv4"] = intent.CanonicalIPv4{Addresses: addresses}
	}
	for _, field := range observed.Fields {
		value, ok := want[field.Field]
		if !ok {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil || field.State != intent.ObservationPresent || string(field.Value) != string(encoded) {
			t.Fatalf("field %s: got %s (state %v), want %s: %v", field.Field, field.Value, field.State, encoded, err)
		}
	}
}
