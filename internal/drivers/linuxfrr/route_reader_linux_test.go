package linuxfrr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func TestFRRVTYReadsBoundedFrames(t *testing.T) {
	for _, test := range []struct {
		name   string
		frame  string
		status byte
		err    error
	}{
		{"success", "{}\x00\x00\x00\x00", 0, nil},
		{"warning", "{}\x00\x00\x00\x01", 1, nil},
		{"truncated", "{}\x00\x00", 0, discovery.ErrReadFailed},
		{"invalid frame", "{}\x00a\x00\x00", 0, discovery.ErrInvalidObservation},
		{"too large", strings.Repeat("x", 1<<20+5), 0, discovery.ErrInvalidObservation},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, server := net.Pipe()
			done := make(chan struct{})
			defer func() {
				_ = client.Close()
				<-done
			}()
			go func() {
				defer close(done)
				defer server.Close()
				command, err := bufio.NewReader(server).ReadString(0)
				if err != nil || command != "show version\x00" {
					t.Errorf("unexpected command frame %q: %v", command, err)
					return
				}
				_, _ = io.WriteString(server, test.frame)
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			output, status, err := (&frrVTY{connection: client}).query(ctx, "show version")
			if status != test.status || !errors.Is(err, test.err) || err == nil && string(output) != "{}" {
				t.Fatalf("got %q status %d, %v", output, status, err)
			}
		})
	}
}

func TestFRRVTYCancellationInterruptsRead(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = bufio.NewReader(server).ReadString(0)
		cancel()
	}()
	if _, _, err := (&frrVTY{connection: client}).query(ctx, "show version"); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
	}
}

func TestFRRStaticRouteObservationLab(t *testing.T) {
	socketDir, phase := os.Getenv("NETSTATE_FRR_OBSERVATION_SOCKET_DIR"), os.Getenv("NETSTATE_FRR_OBSERVATION_PHASE")
	if socketDir == "" {
		t.Skip("run with the isolated open lab observation mode")
	}
	if phase != "active" && phase != "inactive" {
		t.Fatalf("unexpected lab phase %q", phase)
	}
	daemon, err := exec.LookPath("mgmtd")
	if err != nil {
		t.Fatal(err)
	}
	frr, err := user.Lookup("frr")
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.ParseUint(frr.Uid, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := NamespaceFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	learnedID, absentID := staticRouteID, staticRouteID
	learnedID.Name, absentID.Name = "learned", "absent"
	learned := netip.MustParsePrefix("198.18.30.0/24")
	absent := netip.MustParsePrefix("198.51.101.0/24")
	request := routeRequest(staticRouteID, learnedID, absentID)
	device := intent.CanonicalDevice{ID: interfaceDevice, Driver: ID, Interfaces: []intent.InterfaceBinding{staticRouteBinding}}
	target := LocalFRRTarget{
		Device: device, Fingerprint: fingerprint, SocketDirectory: socketDir, DaemonDirectory: filepath.Dir(daemon), DaemonUID: uint32(uid),
		Prefixes: map[intent.ResourceID]netip.Prefix{staticRouteID: staticRoutePrefix, learnedID: learned, absentID: absent},
	}
	opener, err := NewLocalStaticRouteOpener(target)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := driver.NewRegistry(Driver{})
	if err != nil {
		t.Fatal(err)
	}
	service, err := discovery.New(registry, []intent.CanonicalDevice{device}, []discovery.Enrollment{{
		Target: request.Target, Fingerprint: fingerprint, Scope: request.Scope,
	}}, opener, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const nativeRoute = "ip route 198.51.100.0/24 203.0.113.2 transit"
	config := nativeRead(t, "vtysh", "--vty_socket", socketDir, "-c", "show running-config")
	if !strings.Contains(config, nativeRoute+"\n") {
		t.Fatalf("native running config lacked %q", nativeRoute)
	}
	kernel := func(prefix netip.Prefix) string {
		return nativeRead(t, "ip", "-4", "-json", "route", "show", "exact", prefix.String())
	}
	if phase == "active" {
		if !strings.Contains(kernel(staticRoutePrefix), `"gateway":"203.0.113.2"`) {
			t.Fatal("kernel did not install the configured static route")
		}
		waitForRIP(t, socketDir, learned)
		if !strings.Contains(kernel(learned), `"protocol":"rip"`) {
			t.Fatal("kernel did not install the RIP-learned route")
		}
	} else {
		if found := kernel(staticRoutePrefix); strings.TrimSpace(found) != "[]" {
			t.Fatalf("inactive route still installed: %s", found)
		}
		request = routeRequest(staticRouteID, absentID)
	}
	if found := kernel(absent); strings.TrimSpace(found) != "[]" {
		t.Fatalf("unexpected kernel route for absent fixture: %s", found)
	}

	observed, err := service.Discover(t.Context(), request)
	if err != nil || len(observed.Fields) != len(request.Scope)*4 || observed.Complete != (phase == "inactive") ||
		observed.Fingerprint != fingerprint || observed.Capability != routeDiscovery {
		t.Fatalf("unexpected observation: %+v, %v", observed, err)
	}
	egress, err := json.Marshal(intent.CanonicalEndpoint{Device: interfaceDevice, Interface: staticRouteBinding})
	if err != nil {
		t.Fatal(err)
	}
	want := map[intent.ManagedField]string{
		"destination": `"198.51.100.0/24"`, "nextHop": `"203.0.113.2"`, "egress": string(egress), "routingContext": "null",
	}
	for _, field := range observed.Fields {
		switch field.Resource {
		case staticRouteID:
			if field.State != intent.ObservationPresent || string(field.Value) != want[field.Field] {
				t.Errorf("configured route field differs from native configuration: %+v", field)
			}
		case learnedID:
			if field.State != intent.ObservationUnknown || len(field.Value) != 0 {
				t.Errorf("RIP-only route gained a configured value: %+v", field)
			}
		case absentID:
			if field.State != intent.ObservationAbsent || len(field.Value) != 0 {
				t.Errorf("expected confirmed absence: %+v", field)
			}
		default:
			t.Errorf("unexpected route resource: %+v", field.Resource)
		}
	}

	unbound := staticRouteID
	unbound.Name = "unbound"
	if _, err := service.Discover(t.Context(), routeRequest(unbound)); !errors.Is(err, discovery.ErrDenied) {
		t.Fatalf("unbound route: got %v, want denied", err)
	}
	target.DaemonUID++
	wrongPeer, err := NewLocalStaticRouteOpener(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongPeer.OpenReadOnly(t.Context(), request.Target); !errors.Is(err, discovery.ErrIdentityMismatch) {
		t.Fatalf("wrong daemon user: got %v, want identity mismatch", err)
	}
	target.SocketDirectory = t.TempDir()
	missingSocket, err := NewLocalStaticRouteOpener(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := missingSocket.OpenReadOnly(t.Context(), request.Target); !errors.Is(err, discovery.ErrReadFailed) {
		t.Fatalf("missing socket: got %v, want failed read", err)
	}
	if got := nativeRead(t, "vtysh", "--vty_socket", socketDir, "-c", "show running-config"); got != config {
		t.Fatal("route discovery changed the running configuration")
	}
	t.Logf("%s route matched native configuration and kernel readback", phase)
}

func waitForRIP(t *testing.T, socketDir string, prefix netip.Prefix) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		cmd := exec.CommandContext(ctx, "vtysh", "--vty_socket", socketDir, "-d", "zebra", "-c", "show ip route "+prefix.String()+" json")
		data, err := cmd.Output()
		if err == nil && (strings.Contains(string(data), `"protocol":"rip"`) || strings.Contains(string(data), `"protocol": "rip"`)) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("FRR did not receive the RIP-learned fixture: %s", data)
		case <-ticker.C:
		}
	}
}

func nativeRead(t *testing.T, program string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s read failed: %v: %s", program, err, data)
	}
	return string(data)
}
