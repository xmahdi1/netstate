package srlinux

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

type labSecret string

func (s labSecret) Resolve(_ context.Context, ref intent.CredentialRef) (transport.Secret, error) {
	if ref != "secret://lab/srlinux" {
		return transport.Secret{}, transport.ErrUnauthorized
	}
	return transport.NewSecret(string(s)), nil
}

func TestSRLinuxInterfaceObservationLab(t *testing.T) {
	dir := os.Getenv("NETSTATE_SRLINUX_LAB_DIR")
	if dir == "" {
		t.Skip("set NETSTATE_SRLINUX_LAB_DIR in the isolated SR Linux lab")
	}
	verifier, auth := labTransport(t, dir)
	fingerprint := auth.Fingerprint
	down := labPort
	down.Name = "spare"
	device := intent.CanonicalDevice{ID: labDevice, Driver: ID, CredentialRef: auth.CredentialRef,
		Interfaces: []intent.InterfaceBinding{{Name: labPort.Name, Native: "ethernet-1/1"}, {Name: down.Name, Native: "ethernet-1/2"}}}
	opener, err := NewInterfaceOpener(device, verifier, auth)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := driver.NewRegistry(Driver{})
	if err != nil {
		t.Fatal(err)
	}
	upRequest := interfaceRequest(labPort, "adminState", "ipv4", "description")
	downRequest := interfaceRequest(down, "adminState", "ipv4")
	scope := append(slices.Clone(upRequest.Scope), downRequest.Scope...)
	service, err := discovery.New(registry, []intent.CanonicalDevice{device}, []discovery.Enrollment{{
		Target: upRequest.Target, Fingerprint: fingerprint, Scope: scope,
	}}, opener, 25*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	for _, fixture := range []struct {
		request    driver.ObservationRequest
		nativePort string
		readback   string
	}{
		{upRequest, "ethernet-1/1", "readback-up.txt"},
		{downRequest, "ethernet-1/2", "readback-down.txt"},
	} {
		admin, prefixes := nativeInterfaceReadback(t, fixture.nativePort, string(labFile(t, dir, fixture.readback)))
		observed, err := service.Discover(t.Context(), fixture.request)
		if err != nil || len(observed.Fields) != len(fixture.request.Scope[0].Fields) || observed.Complete ||
			observed.Fingerprint != fingerprint || observed.Capability != interfaceDiscovery || observed.Device != labDevice {
			t.Fatalf("unexpected observation: %+v, %v", observed, err)
		}
		for _, field := range observed.Fields {
			switch field.Field {
			case "adminState":
				if field.State != intent.ObservationPresent || string(field.Value) != fmt.Sprintf("%q", admin) {
					t.Errorf("admin state for %s differs from CLI: %+v", fixture.nativePort, field)
				}
			case "ipv4":
				if len(prefixes) == 0 {
					if field.State != intent.ObservationUnknown {
						t.Errorf("expected unknown IPv4 state for %s: %+v", fixture.nativePort, field)
					}
					continue
				}
				var value intent.CanonicalIPv4
				if err := json.Unmarshal(field.Value, &value); err != nil || field.State != intent.ObservationPresent ||
					!slices.Equal(value.Addresses, prefixes) || value.RoutingContext != nil {
					t.Errorf("IPv4 state for %s differs from CLI: %+v, %v", fixture.nativePort, field, err)
				}
			case "description":
				if field.State != intent.ObservationUnknown {
					t.Errorf("unexpected description state: %+v", field)
				}
			}
		}
	}

	unbound := labPort
	unbound.Name = "unbound"
	if _, err := service.Discover(t.Context(), interfaceRequest(unbound, "adminState")); !errors.Is(err, discovery.ErrDenied) {
		t.Fatalf("unbound interface read: got %v, want denied", err)
	}
	full, err := service.Discover(t.Context(), interfaceRequest(labPort, "adminState", "ipv4"))
	if err != nil || !full.Complete || len(full.Fields) != 2 {
		t.Fatalf("unexpected complete observation: %+v, %v", full, err)
	}
}

func labTransport(t *testing.T, dir string) (*transport.Verifier, transport.GNMIAuthentication) {
	t.Helper()
	address, err := netip.ParseAddrPort(os.Getenv("NETSTATE_SRLINUX_LAB_ADDRESS"))
	if err != nil {
		t.Fatal("NETSTATE_SRLINUX_LAB_ADDRESS must be an IP and port")
	}
	roots := x509.NewCertPool()
	certBytes := labFile(t, dir, "server.pem")
	block, _ := pem.Decode(certBytes)
	if block == nil || !roots.AppendCertsFromPEM(certBytes) {
		t.Fatal("expected a lab server certificate in server.pem")
	}
	secret := labSecret(strings.TrimSpace(string(labFile(t, dir, "reader.pass"))))
	verifier, err := transport.NewVerifier(nil, []transport.TLSEnrollment{{
		Endpoint:   transport.Endpoint{Device: labDevice, Address: address},
		ServerName: "srl-test", Roots: roots,
	}}, secret, 25*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return verifier, transport.GNMIAuthentication{
		User: "netstate-read", CredentialRef: "secret://lab/srlinux", Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes)),
	}
}

func labFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func nativeInterfaceReadback(t *testing.T, port, data string) (intent.AdminState, []netip.Prefix) {
	t.Helper()
	var admin intent.AdminState
	var prefixes []netip.Prefix
	for line := range strings.SplitSeq(data, "\n") {
		path, found := strings.CutPrefix(line, "set / interface "+port+" ")
		if !found {
			continue
		}
		switch path {
		case "admin-state enable":
			admin = intent.AdminUp
		case "admin-state disable":
			admin = intent.AdminDown
		}
		if text, found := strings.CutPrefix(path, "subinterface 0 ipv4 address "); found {
			prefix, err := netip.ParsePrefix(text)
			if err != nil {
				t.Fatal(err)
			}
			prefixes = append(prefixes, prefix)
		}
	}
	if admin == "" {
		t.Fatalf("CLI output did not include %s admin state", port)
	}
	slices.SortFunc(prefixes, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	return admin, prefixes
}
