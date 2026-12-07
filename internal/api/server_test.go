package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func serverIdentity(t *testing.T) (*Authorizer, string, string, string) {
	t.Helper()
	token, digest := testToken("server")
	rotated, rotatedDigest := testToken("server rotated")
	other, otherDigest := testToken("other server user")
	auth, err := NewAuthorizer([]IdentityConfig{
		{ID: "server-user", TokenDigests: []string{digest, rotatedDigest}, Global: []Permission{ServerRead},
			Workspaces: map[string][]Role{redWorkspace: {Planner}}},
		{ID: "other-user", TokenDigests: []string{otherDigest}, Global: []Permission{ServerRead},
			Workspaces: map[string][]Role{blueWorkspace: {Planner}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return auth, token, rotated, other
}

func TestServerListenerRequiresTLSOutsideLoopback(t *testing.T) {
	auth, _, _, _ := serverIdentity(t)
	local, err := NewServer(ServerConfig{}, auth)
	if err != nil || local.http.Addr != "127.0.0.1:8080" || local.http.TLSConfig != nil {
		t.Fatal("expected a loopback default")
	}
	cert, key, _ := serverCertificate(t, net.IPv4(127, 0, 0, 1))
	for _, test := range []struct {
		name    string
		config  ServerConfig
		wantTLS bool
		wantErr bool
	}{
		{name: "IPv6 loopback", config: ServerConfig{Listen: "[::1]:8080"}},
		{"remote plaintext", ServerConfig{Listen: "192.0.2.1:8080"}, false, true},
		{"wildcard plaintext", ServerConfig{Listen: "0.0.0.0:8080"}, false, true},
		{"mapped remote plaintext", ServerConfig{Listen: "[::ffff:192.0.2.1]:8080"}, false, true},
		{"hostname", ServerConfig{Listen: "localhost:8080"}, false, true},
		{"partial TLS", ServerConfig{CertificateFile: cert}, false, true},
		{"invalid TLS", ServerConfig{CertificateFile: key, PrivateKeyFile: cert}, false, true},
		{"remote TLS", ServerConfig{Listen: "192.0.2.1:8080", CertificateFile: cert, PrivateKeyFile: key}, true, false},
		{"loopback TLS", ServerConfig{CertificateFile: cert, PrivateKeyFile: key}, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, err := NewServer(test.config, auth)
			if test.wantErr {
				if server != nil || !errors.Is(err, ErrInvalidServerConfig) || strings.Contains(err.Error(), key) {
					t.Fatalf("unsafe configuration returned %v", err)
				}
				return
			}
			if err != nil || (server.http.TLSConfig != nil) != test.wantTLS {
				t.Fatalf("unexpected server TLS policy: %v", err)
			}
		})
	}
}

func TestServerServesAuthenticatedTLS(t *testing.T) {
	auth, token, _, _ := serverIdentity(t)
	cert, key, roots := serverCertificate(t, net.IPv4(127, 0, 0, 1))
	server, err := NewServer(ServerConfig{CertificateFile: cert, PrivateKeyFile: key}, auth)
	if err != nil {
		t.Fatal(err)
	}
	server.Handle("GET /api/v1/healthz", ServerRead, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	address := serveFixture(t, server)
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+address+"/api/v1/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent || response.TLS == nil {
		t.Fatalf("authenticated TLS returned %d", response.StatusCode)
	}
}

func TestServerBoundsSlowRequests(t *testing.T) {
	auth, token, _, _ := serverIdentity(t)
	server, err := NewServer(ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	if server.http.ReadHeaderTimeout <= 0 || server.http.ReadTimeout <= 0 || server.http.MaxHeaderBytes <= 0 ||
		server.http.IdleTimeout <= 0 || server.http.WriteTimeout <= 0 {
		t.Fatal("the listener must bound HTTP connections")
	}
	server.http.ReadTimeout = 150 * time.Millisecond
	server.Handle("POST /api/v1/check", ServerRead, http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("slow request reached the handler")
	}))
	address := serveFixture(t, server)
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "POST /api/v1/check HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: 8\r\nConnection: close\r\n\r\n{", address, token); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(conn)
	if err != nil || !bytes.Contains(response, []byte(`"code":"invalid_request"`)) {
		t.Fatalf("slow request did not time out with a sanitized response: %v", err)
	}
	if bytes.Contains(response, []byte(token)) {
		t.Fatal("slow request response contained a token")
	}
}

func TestServerBoundsBodiesAndRejectsUnsupportedJSON(t *testing.T) {
	auth, token, _, _ := serverIdentity(t)
	server, err := NewServer(ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	dispatched := 0
	server.Handle("POST /api/v1/check", ServerRead, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ref DeviceRef
		if DecodeRequest(w, r, &ref) {
			dispatched++
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	const valid = `{"name":"edge"}`
	exactLimit := valid + strings.Repeat(" ", maxRequestBytes-len(valid))
	for _, test := range []struct {
		name, body, contentType, code string
		chunked                       bool
		status                        int
	}{
		{"large body", strings.Repeat("x", maxRequestBytes+1), "application/json", "request_too_large", false, 413},
		{"large streamed body", strings.Repeat("x", maxRequestBytes+1), "application/json", "request_too_large", true, 413},
		{"wrong media type", `{"name":"edge"}`, "text/plain", "unsupported_media_type", false, 415},
		{"endpoint field", `{"name":"edge","address":"192.0.2.30"}`, "application/json", "invalid_request", false, 400},
		{"duplicate target name", `{"name":"edge","name":"other"}`, "application/json", "invalid_request", false, 400},
		{"extra value", `{"name":"edge"} {}`, "application/json", "invalid_request", false, 400},
		{"empty object missing", `null`, "application/json", "invalid_request", false, 400},
		{"valid request", `{"name":"edge"}`, "application/json; charset=utf-8", "", false, 204},
		{"body at the limit", exactLimit, "application/json", "", true, 204},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/check", strings.NewReader(test.body))
			if test.chunked {
				req.ContentLength = -1
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", test.contentType)
			rec := httptest.NewRecorder()
			server.http.Handler.ServeHTTP(rec, req)
			if rec.Code != test.status {
				t.Fatalf("got status %d, want %d", rec.Code, test.status)
			}
			if test.code != "" {
				assertProblem(t, rec, test.code)
			}
		})
	}
	if dispatched != 2 {
		t.Fatalf("valid handler executed %d times", dispatched)
	}
	if len(server.limits.active) != 0 {
		t.Fatal("completed or refused requests held admission slots")
	}
}

func TestServerLimitsRequestsPerActor(t *testing.T) {
	auth, token, rotated, other := serverIdentity(t)
	server, err := NewServer(ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	server.limits.now = func() time.Time { return now }
	server.Handle("GET /api/v1/check", ServerRead, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	get := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/check", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		server.http.Handler.ServeHTTP(rec, req)
		return rec
	}
	for i := range requestsPerMinute {
		if rec := get(token); rec.Code != http.StatusNoContent {
			t.Fatalf("request %d was limited early", i+1)
		}
	}
	rec := get(rotated)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != strconv.Itoa(60) {
		t.Fatal("the rotated token bypassed the actor limit")
	}
	assertProblem(t, rec, "rate_limited")
	if rec := get(other); rec.Code != http.StatusNoContent {
		t.Fatal("one caller exhausted another caller's limit")
	}
	now = now.Add(time.Minute)
	if rec := get(token); rec.Code != http.StatusNoContent {
		t.Fatal("the limit did not reset after one minute")
	}
}

func serveFixture(t *testing.T, server *Server) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		if server.http.TLSConfig != nil {
			done <- server.http.ServeTLS(listener, "", "")
		} else {
			done <- server.http.Serve(listener)
		}
	}()
	t.Cleanup(func() {
		_ = server.http.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("server exited unexpectedly: %v", err)
		}
	})
	return listener.Addr().String()
}

func serverCertificate(t *testing.T, address net.IP) (string, string, *x509.CertPool) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{address},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	keyFile := filepath.Join(filepath.Dir(certFile), "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})
	if err := os.WriteFile(certFile, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	defer clear(keyPEM)
	if err := os.WriteFile(keyFile, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("could not trust the test certificate")
	}
	return certFile, keyFile, roots
}
