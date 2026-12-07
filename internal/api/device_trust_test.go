package api

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

func testWorkspaceTrust(roots *x509.CertPool, address netip.AddrPort) WorkspaceTrust {
	device := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}}
	return WorkspaceTrust{WorkspaceID: redWorkspace, WorkspaceName: device.Workspace,
		Allowed: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
		TLS: []transport.TLSEnrollment{{
			Endpoint: transport.Endpoint{Device: device, Address: address}, ServerName: address.Addr().String(), Roots: roots,
		}},
	}
}

func TestDeviceTrustRequiresScopedAllowlist(t *testing.T) {
	_, _, roots := serverCertificate(t, net.IPv4(192, 0, 2, 2))
	for _, test := range []struct {
		name    string
		address string
		mutate  func(*WorkspaceTrust)
	}{
		{"unlisted addr", "198.51.100.2:443", nil},
		{"loopback", "127.0.0.1:443", permitAllTestAddresses},
		{"link local", "169.254.169.254:443", permitAllTestAddresses},
		{"mapped loopback", "[::ffff:127.0.0.1]:443", permitAllTestAddresses},
		{"unspecified", "0.0.0.0:443", permitAllTestAddresses},
		{"multicast", "224.0.0.1:443", permitAllTestAddresses},
		{"missing allowlist", "192.0.2.2:443", func(c *WorkspaceTrust) { c.Allowed = nil }},
		{"wrong workspace name", "192.0.2.2:443", func(c *WorkspaceTrust) { c.WorkspaceName = "another" }},
		{"unverified TLS", "192.0.2.2:443", func(c *WorkspaceTrust) { c.TLS[0].Roots = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := testWorkspaceTrust(roots, netip.MustParseAddrPort(test.address))
			if test.mutate != nil {
				test.mutate(&config)
			}
			registry, err := NewDeviceTrust([]WorkspaceTrust{config}, time.Second)
			if registry != nil || !errors.Is(err, ErrInvalidDeviceTrust) || strings.Contains(err.Error(), test.address) {
				t.Fatalf("unsafe device configuration returned %v", err)
			}
		})
	}
}

func permitAllTestAddresses(config *WorkspaceTrust) {
	config.Allowed = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}
}

func TestDeviceTrustDeniesWithoutVerifiedDiscoverPermission(t *testing.T) {
	_, _, roots := serverCertificate(t, net.IPv4(192, 0, 2, 2))
	config := testWorkspaceTrust(roots, netip.MustParseAddrPort("192.0.2.2:443"))
	registry, err := NewDeviceTrust([]WorkspaceTrust{config}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if session, err := registry.OpenTLS(t.Context(), DeviceRef{Name: "edge"}); session != nil || !errors.Is(err, transport.ErrUnauthorized) {
		t.Fatalf("device opened without a request identity: %v", err)
	}

	token, digest := testToken("device reader without discovery")
	auth, err := NewAuthorizer([]IdentityConfig{{ID: "viewer", TokenDigests: []string{digest},
		Workspaces: map[string][]Role{redWorkspace: {Viewer}}}})
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	checked := false
	server.Handle("GET /api/v1/workspaces/{workspaceId}/check", WorkspaceRead, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checked = true
		if session, err := registry.OpenTLS(r.Context(), DeviceRef{Name: "edge"}); session != nil || !errors.Is(err, transport.ErrUnauthorized) {
			t.Errorf("workspace read permission permitted a device connection")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/"+redWorkspace+"/check", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	server.http.Handler.ServeHTTP(response, req)
	if !checked || response.Code != http.StatusNoContent {
		t.Fatal("the read route never tested the device guard")
	}
}

func TestEnrolledDeviceTLSLab(t *testing.T) {
	outer := os.Getenv("NETSTATE_API_TRUST_OUTER_NET")
	if outer == "" {
		t.Skip("run inside an isolated namespace with 192.0.2.2/32 on loopback")
	}
	namespace, err := os.Readlink("/proc/thread-self/ns/net")
	interfaces, listErr := net.Interfaces()
	if err != nil || listErr != nil || namespace == outer || len(interfaces) != 1 || interfaces[0].Name != "lo" {
		t.Fatal("run only in an isolated namespace with loopback")
	}
	address := net.IPv4(192, 0, 2, 2)
	certFile, keyFile, roots := serverCertificate(t, address)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: address})
	if err != nil {
		t.Fatal(err)
	}
	fixture := tls.NewListener(raw, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	var accepted atomic.Int32
	handshakes := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := fixture.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			err = conn.(*tls.Conn).HandshakeContext(t.Context())
			select {
			case handshakes <- err:
			default:
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = fixture.Close()
		<-done
	})
	auth, token, _, other := serverIdentity(t)
	enrollment := testWorkspaceTrust(roots, raw.Addr().(*net.TCPAddr).AddrPort())
	registry, err := NewDeviceTrust([]WorkspaceTrust{enrollment}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	server.Handle("POST /api/v1/workspaces/{workspaceId}/probe", DeviceDiscover, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ref DeviceRef
		if !DecodeRequest(w, r, &ref) {
			return
		}
		session, err := registry.OpenTLS(r.Context(), ref)
		switch {
		case errors.Is(err, transport.ErrUnauthorized):
			writeProblem(w, CorrelationID(r.Context()), http.StatusNotFound, "not_found")
		case err != nil:
			t.Error("authorized device TLS could not be established")
			writeProblem(w, CorrelationID(r.Context()), http.StatusServiceUnavailable, "transport_unavailable")
		default:
			defer session.Close()
			select {
			case err := <-handshakes:
				if err != nil {
					t.Errorf("device TLS handshake did not finish: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("device TLS handshake did not settle")
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	call := func(workspace, credential, body string, status int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+workspace+"/probe", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+credential)
		rec := httptest.NewRecorder()
		server.http.Handler.ServeHTTP(rec, req)
		if rec.Code != status || strings.Contains(rec.Body.String(), credential) {
			t.Fatalf("unexpected probe status %d, want %d", rec.Code, status)
		}
	}
	call(redWorkspace, token, `{"name":"edge","address":"`+raw.Addr().String()+`"}`, 400)
	call(redWorkspace, token, `{"name":"192.0.2.2"}`, 404)
	call(redWorkspace, token, `{"name":"unlisted"}`, 404)
	call(redWorkspace, other, `{"name":"edge"}`, 404)
	call(blueWorkspace, other, `{"name":"edge"}`, 404)
	if accepted.Load() != 0 {
		t.Fatal("an unauthorized device request reached the TLS listener")
	}
	call(redWorkspace, token, `{"name":"edge"}`, 204)
	if accepted.Load() != 1 {
		t.Fatal("the enrolled connection did not reach exactly one TLS listener")
	}
}
