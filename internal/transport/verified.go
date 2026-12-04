// Package transport opens bounded sessions to explicitly enrolled devices.
package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"golang.org/x/crypto/ssh"
)

var (
	ErrInvalidEnrollment = errors.New("invalid transport enrollment")
	ErrUnauthorized      = errors.New("target is not authorized for this transport")
	ErrUntrusted         = errors.New("device identity could not be verified")
	ErrCredential        = errors.New("device credential could not be resolved")
	ErrTimeout           = errors.New("device transport deadline exceeded")
	ErrConnection        = errors.New("device transport connection failed")
)

type Endpoint struct {
	Device  intent.ResourceID
	Address netip.AddrPort
}

// SSHEnrollment pins a public key obtained through a trusted channel.
// HostKey is its wire representation, as returned by ssh.PublicKey.Marshal.
type SSHEnrollment struct {
	Endpoint
	HostKey       []byte
	User          string
	CredentialRef intent.CredentialRef
}

// TLSEnrollment binds a certificate identity and explicit roots to an address.
type TLSEnrollment struct {
	Endpoint
	ServerName string
	Roots      *x509.CertPool
}

type sshEndpoint struct {
	address       netip.AddrPort
	hostKey       ssh.PublicKey
	user          string
	credentialRef intent.CredentialRef
}

type tlsEndpoint struct {
	address netip.AddrPort
	config  *tls.Config
}

// Verifier is constructed by trusted application code. Each open uses only
// the address and trust material enrolled for that device and transport.
type Verifier struct {
	ssh      map[intent.ResourceID]sshEndpoint
	tls      map[intent.ResourceID]tlsEndpoint
	resolver SecretResolver
	timeout  time.Duration
}

func NewVerifier(sshTargets []SSHEnrollment, tlsTargets []TLSEnrollment, resolver SecretResolver, timeout time.Duration) (*Verifier, error) {
	if timeout <= 0 || (len(sshTargets) > 0 && resolver == nil) {
		return nil, ErrInvalidEnrollment
	}
	verifier := &Verifier{
		ssh:      make(map[intent.ResourceID]sshEndpoint, len(sshTargets)),
		tls:      make(map[intent.ResourceID]tlsEndpoint, len(tlsTargets)),
		resolver: resolver,
		timeout:  timeout,
	}
	for _, target := range sshTargets {
		if !validEndpoint(target.Endpoint) || !validIdentity(target.User) || target.CredentialRef.Validate() != nil {
			return nil, ErrInvalidEnrollment
		}
		if _, exists := verifier.ssh[target.Device]; exists {
			return nil, ErrInvalidEnrollment
		}
		hostKey, err := ssh.ParsePublicKey(bytes.Clone(target.HostKey))
		if err != nil {
			return nil, ErrInvalidEnrollment
		}
		verifier.ssh[target.Device] = sshEndpoint{
			address: target.Address, hostKey: hostKey, user: target.User, credentialRef: target.CredentialRef,
		}
	}
	for _, target := range tlsTargets {
		if !validEndpoint(target.Endpoint) || !validIdentity(target.ServerName) || target.Roots == nil {
			return nil, ErrInvalidEnrollment
		}
		if _, exists := verifier.tls[target.Device]; exists {
			return nil, ErrInvalidEnrollment
		}
		verifier.tls[target.Device] = tlsEndpoint{
			address: target.Address,
			config: &tls.Config{
				RootCAs:    target.Roots.Clone(),
				ServerName: target.ServerName,
				MinVersion: tls.VersionTLS12,
			},
		}
	}
	return verifier, nil
}

func validEndpoint(endpoint Endpoint) bool {
	device := endpoint.Device
	address := endpoint.Address.Addr()
	unmapped := address.Unmap()
	return device.Kind == intent.DeviceKind && device.Workspace != "" && device.Name != "" &&
		address.IsValid() && address.Zone() == "" && !unmapped.IsUnspecified() && !unmapped.IsMulticast() && endpoint.Address.Port() != 0
}

func validIdentity(value string) bool {
	return value != "" && !strings.ContainsAny(value, " \t\r\n\x00")
}

// Session owns an authenticated connection. The context and timeout bound the
// connection lifetime. Protocol operations belong to higher-level adapters.
type Session struct {
	close func()
}

func (s *Session) Close() error {
	if s.close != nil {
		s.close()
	}
	return nil
}

func (v *Verifier) OpenSSH(ctx context.Context, device intent.ResourceID) (*Session, error) {
	target, allowed := v.ssh[device]
	if !allowed {
		return nil, ErrUnauthorized
	}
	return v.open(ctx, target.address, func(ctx context.Context, conn net.Conn) (io.Closer, error) {
		checkHostKey := ssh.FixedHostKey(target.hostKey)
		var suppliedCredential bool
		config := ssh.ClientConfig{
			User: target.user,
			HostKeyCallback: func(host string, remote net.Addr, key ssh.PublicKey) error {
				if err := checkHostKey(host, remote, key); err != nil {
					return ErrUntrusted
				}
				return nil
			},
			Auth: []ssh.AuthMethod{ssh.PasswordCallback(func() (string, error) {
				// SSH calls this only after the server key has been verified.
				secret, err := v.resolver.Resolve(ctx, target.credentialRef)
				if err != nil || secret.value == "" {
					return "", ErrCredential
				}
				suppliedCredential = true
				return secret.value, nil
			})},
		}
		connSSH, channels, requests, err := ssh.NewClientConn(conn, target.address.String(), &config)
		if err != nil {
			return nil, err
		}
		if !suppliedCredential {
			_ = connSSH.Close()
			return nil, ErrCredential
		}
		return ssh.NewClient(connSSH, channels, requests), nil
	})
}

func (v *Verifier) OpenTLS(ctx context.Context, device intent.ResourceID) (*Session, error) {
	target, allowed := v.tls[device]
	if !allowed {
		return nil, ErrUnauthorized
	}
	return v.open(ctx, target.address, func(ctx context.Context, conn net.Conn) (io.Closer, error) {
		client := tls.Client(conn, target.config)
		if err := client.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		return client, nil
	})
}

func (v *Verifier) open(
	ctx context.Context,
	address netip.AddrPort,
	handshake func(context.Context, net.Conn) (io.Closer, error),
) (*Session, error) {
	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address.String())
	if err != nil {
		defer cancel()
		return nil, safeError(ctx, err)
	}

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	release := func() {
		stop()
		cancel()
		_ = conn.Close()
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		defer release()
		return nil, safeError(ctx, err)
	}

	wire, err := handshake(ctx, conn)
	if err != nil {
		defer release()
		return nil, safeError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		defer release()
		_ = wire.Close()
		return nil, safeError(ctx, err)
	}
	return &Session{close: sync.OnceFunc(func() {
		release()
		_ = wire.Close()
	})}, nil
}

// safeError discards backend or peer text, which may contain secrets.
func safeError(ctx context.Context, err error) error {
	if ctx.Err() == context.Canceled || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var timeout net.Error
	if ctx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &timeout) && timeout.Timeout() {
		return ErrTimeout
	}
	var certError *tls.CertificateVerificationError
	if errors.Is(err, ErrUntrusted) || errors.As(err, &certError) {
		return ErrUntrusted
	}
	if errors.Is(err, ErrCredential) {
		return ErrCredential
	}
	return ErrConnection
}
