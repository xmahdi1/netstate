package transport_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
	"golang.org/x/crypto/ssh"
)

var device = intent.ResourceID{
	Workspace:   "lab",
	ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"},
}

const reference intent.CredentialRef = "secret://lab/edge"

const fixturePassword = "fixture-secret-for-redaction-test"

type resolverFunc func(context.Context, intent.CredentialRef) (transport.Secret, error)

func (f resolverFunc) Resolve(ctx context.Context, ref intent.CredentialRef) (transport.Secret, error) {
	return f(ctx, ref)
}

func TestSSHVerificationAndCredentialResolution(t *testing.T) {
	for _, test := range []struct {
		name      string
		wrongKey  bool
		resolve   error
		noAuth    bool
		want      error
		wantCalls int
	}{
		{name: "verified", wantCalls: 1},
		{name: "wrong key", wrongKey: true, want: transport.ErrUntrusted},
		{name: "resolver rejected", resolve: errors.New(fixturePassword), want: transport.ErrCredential, wantCalls: 1},
		{name: "uncredentialed server", noAuth: true, want: transport.ErrCredential},
	} {
		t.Run(test.name, func(t *testing.T) {
			signer := sshHostKey(t)
			address, _ := listen(t, func(conn net.Conn) {
				config := &ssh.ServerConfig{
					NoClientAuth: test.noAuth,
					PasswordCallback: func(info ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
						if info.User() != "lab-reader" || string(password) != fixturePassword {
							return nil, errors.New("invalid fixture credential")
						}
						return nil, nil
					},
				}
				config.AddHostKey(signer)
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					_ = channel.Reject(ssh.Prohibited, "fixture only")
				}
			})
			pin := signer.PublicKey()
			if test.wrongKey {
				pin = sshHostKey(t).PublicKey()
			}
			calls := 0
			resolve := resolverFunc(func(_ context.Context, ref intent.CredentialRef) (transport.Secret, error) {
				calls++
				if ref != reference {
					t.Errorf("unexpected reference passed to resolver")
				}
				return transport.NewSecret(fixturePassword), test.resolve
			})
			pinBytes := pin.Marshal()
			verifier := newVerifier(t, []transport.SSHEnrollment{{
				Endpoint: transport.Endpoint{Device: device, Address: address},
				HostKey:  pinBytes, User: "lab-reader", CredentialRef: reference,
			}}, nil, resolve, 2*time.Second)
			clear(pinBytes)
			session, err := verifier.OpenSSH(t.Context(), device)
			if session != nil {
				defer session.Close()
			}
			if !errors.Is(err, test.want) || (session == nil) != (test.want != nil) {
				t.Fatalf("SSH result = %v, want %v", err, test.want)
			}
			if err != nil && strings.Contains(err.Error(), fixturePassword) {
				t.Error("SSH diagnostic exposed a credential")
			}
			if calls != test.wantCalls {
				t.Errorf("resolver calls = %d, want %d", calls, test.wantCalls)
			}
		})
	}
}

func TestSSHConnectionLostDuringAuthentication(t *testing.T) {
	signer := sshHostKey(t)
	authenticated := make(chan struct{})
	address, closed := listen(t, func(conn net.Conn) {
		config := &ssh.ServerConfig{
			PasswordCallback: func(info ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
				if info.User() != "lab-reader" || string(password) != fixturePassword {
					return nil, errors.New("invalid fixture credential")
				}
				close(authenticated)
				_ = conn.Close()
				return nil, nil
			},
		}
		config.AddHostKey(signer)
		if session, _, _, err := ssh.NewServerConn(conn, config); err == nil {
			_ = session.Close()
			t.Error("SSH negotiation completed after the connection closed")
		}
	})
	resolutions := 0
	verifier := newVerifier(t, []transport.SSHEnrollment{{
		Endpoint: transport.Endpoint{Device: device, Address: address},
		HostKey:  signer.PublicKey().Marshal(), User: "lab-reader", CredentialRef: reference,
	}}, nil, resolverFunc(func(context.Context, intent.CredentialRef) (transport.Secret, error) {
		resolutions++
		return transport.NewSecret(fixturePassword), nil
	}), 3*time.Second)
	session, err := verifier.OpenSSH(t.Context(), device)
	<-closed
	if session != nil || !errors.Is(err, transport.ErrConnection) || resolutions != 1 {
		t.Fatalf("SSH result with a lost connection: session=%v, error=%v, credential resolutions=%d", session != nil, err, resolutions)
	}
	select {
	case <-authenticated:
	default:
		t.Fatal("the connection never reached password authentication")
	}
}

func TestTLSVerification(t *testing.T) {
	for _, test := range []struct {
		name       string
		unknownCA  bool
		serverName string
		want       error
	}{
		{name: "verified", serverName: "lab.example"},
		{name: "wrong name", serverName: "other.example", want: transport.ErrUntrusted},
		{name: "unknown CA", serverName: "lab.example", unknownCA: true, want: transport.ErrUntrusted},
	} {
		t.Run(test.name, func(t *testing.T) {
			cert, roots := tlsFixture(t)
			address, closed := listen(t, func(conn net.Conn) {
				server := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := server.Handshake(); err == nil {
					_, _ = io.Copy(io.Discard, server)
				}
			})
			if test.unknownCA {
				roots = x509.NewCertPool()
			}
			verifier := newVerifier(t, nil, []transport.TLSEnrollment{{
				Endpoint:   transport.Endpoint{Device: device, Address: address},
				ServerName: test.serverName,
				Roots:      roots,
			}}, nil, 2*time.Second)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			session, err := verifier.OpenTLS(ctx, device)
			if session != nil {
				defer session.Close()
			}
			if !errors.Is(err, test.want) || (session == nil) != (test.want != nil) {
				t.Fatalf("TLS result = %v, want %v", err, test.want)
			}
			// A successful handshake leaves the socket subject to the caller's context.
			cancel()
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("peer connection stayed open")
			}
		})
	}
}

func TestUnauthorizedCrossWorkspaceTarget(t *testing.T) {
	signer := sshHostKey(t)
	address, _ := listen(t, func(net.Conn) {
		t.Error("attempted to dial before authorizing the target")
	})
	resolver := resolverFunc(func(context.Context, intent.CredentialRef) (transport.Secret, error) {
		t.Error("resolver was called")
		return transport.Secret{}, errors.New(fixturePassword)
	})
	verifier := newVerifier(t, []transport.SSHEnrollment{{
		Endpoint: transport.Endpoint{Device: device, Address: address},
		HostKey:  signer.PublicKey().Marshal(), User: "lab-reader", CredentialRef: reference,
	}}, nil, resolver, time.Second)
	other := device
	other.Workspace = "other"
	for _, target := range []intent.ResourceID{other, {}} {
		if _, err := verifier.OpenSSH(t.Context(), target); !errors.Is(err, transport.ErrUnauthorized) {
			t.Errorf("SSH target result = %v, want unauthorized", err)
		}
	}
	if _, err := verifier.OpenTLS(t.Context(), device); !errors.Is(err, transport.ErrUnauthorized) {
		t.Errorf("unenrolled TLS result = %v, want unauthorized", err)
	}
}

func TestCancelPendingHandshake(t *testing.T) {
	accepted := make(chan struct{})
	address, closed := listen(t, func(conn net.Conn) {
		close(accepted)
		_, _ = io.Copy(io.Discard, conn)
	})
	verifier := newVerifier(t, nil, []transport.TLSEnrollment{{
		Endpoint:   transport.Endpoint{Device: device, Address: address},
		ServerName: "lab.example", Roots: x509.NewCertPool(),
	}}, nil, 2*time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		session, err := verifier.OpenTLS(ctx, device)
		if session != nil {
			_ = session.Close()
		}
		result <- err
	}()
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("fixture accepted no connection")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Errorf("handshake result = %v, want cancellation", err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("peer connection stayed open")
	}
}

func TestHandshakeDeadline(t *testing.T) {
	for _, protocol := range []string{"ssh", "tls"} {
		t.Run(protocol, func(t *testing.T) {
			address, closed := listen(t, func(conn net.Conn) {
				// Accept the connection without speaking either protocol.
				_, _ = io.Copy(io.Discard, conn)
			})
			signer := sshHostKey(t)
			resolver := resolverFunc(func(context.Context, intent.CredentialRef) (transport.Secret, error) {
				t.Error("resolver was called before verification")
				return transport.Secret{}, errors.New(fixturePassword)
			})
			endpoint := transport.Endpoint{Device: device, Address: address}
			verifier := newVerifier(t, []transport.SSHEnrollment{{
				Endpoint: endpoint, HostKey: signer.PublicKey().Marshal(), User: "lab-reader", CredentialRef: reference,
			}}, []transport.TLSEnrollment{{
				Endpoint: endpoint, ServerName: "lab.example", Roots: x509.NewCertPool(),
			}}, resolver, 250*time.Millisecond)
			open := verifier.OpenSSH
			if protocol == "tls" {
				open = verifier.OpenTLS
			}
			if _, err := open(t.Context(), device); !errors.Is(err, transport.ErrTimeout) {
				t.Fatalf("handshake result = %v, want timeout", err)
			}
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("peer connection stayed open")
			}
		})
	}
}

func TestEnrollmentRejectsAmbiguousAndUnsafeTargets(t *testing.T) {
	signer := sshHostKey(t)
	resolver := resolverFunc(func(context.Context, intent.CredentialRef) (transport.Secret, error) {
		return transport.Secret{}, errors.New(fixturePassword)
	})
	target := transport.SSHEnrollment{
		Endpoint: transport.Endpoint{Device: device, Address: netip.MustParseAddrPort("192.0.2.2:22")},
		HostKey:  signer.PublicKey().Marshal(), User: "lab-reader", CredentialRef: reference,
	}
	if _, err := transport.NewVerifier([]transport.SSHEnrollment{target, target}, nil, resolver, time.Second); !errors.Is(err, transport.ErrInvalidEnrollment) {
		t.Errorf("duplicate target result = %v, want invalid enrollment", err)
	}
	target.Address = netip.MustParseAddrPort("[::ffff:0.0.0.0]:22")
	if _, err := transport.NewVerifier([]transport.SSHEnrollment{target}, nil, resolver, time.Second); !errors.Is(err, transport.ErrInvalidEnrollment) {
		t.Errorf("mapped unspecified target result = %v, want invalid enrollment", err)
	}
	target.Address = netip.MustParseAddrPort("192.0.2.2:22")
	target.CredentialRef = intent.CredentialRef(fixturePassword)
	if _, err := transport.NewVerifier([]transport.SSHEnrollment{target}, nil, resolver, time.Second); !errors.Is(err, transport.ErrInvalidEnrollment) ||
		strings.Contains(err.Error(), fixturePassword) {
		t.Errorf("expected a safe invalid-enrollment diagnostic")
	}
}

func TestSecretRedaction(t *testing.T) {
	value := transport.NewSecret(fixturePassword)
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range []string{fmt.Sprint(value), fmt.Sprintf("%+v %#v %q", value, value, value), string(payload)} {
		if strings.Contains(result, fixturePassword) || !strings.Contains(result, "[redacted]") {
			t.Fatal("secret was exposed or the redaction marker was missing")
		}
	}
}

func newVerifier(t *testing.T, ssh []transport.SSHEnrollment, tls []transport.TLSEnrollment, resolver transport.SecretResolver, timeout time.Duration) *transport.Verifier {
	t.Helper()
	v, err := transport.NewVerifier(ssh, tls, resolver, timeout)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func listen(t *testing.T, handler func(net.Conn)) (netip.AddrPort, <-chan struct{}) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	go func() {
		defer close(done)
		conn, err := listener.AcceptTCP()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
		handler(conn)
	}()
	return listener.Addr().(*net.TCPAddr).AddrPort(), done
}

func sshHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func tlsFixture(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"lab.example"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, roots
}
