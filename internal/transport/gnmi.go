package transport

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"sync"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/intent"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

var ErrGNMINotFound = errors.New("gNMI path was not found")

// GNMIAuthentication binds a read account and a leaf certificate fingerprint
// to an enrolled TLS endpoint.
type GNMIAuthentication struct {
	User          string
	CredentialRef intent.CredentialRef
	Fingerprint   string
}

// GNMIReader provides bounded Get RPCs on one enrolled gNMI endpoint.
type GNMIReader struct {
	*gnmiSession
}

type gnmiSession struct {
	client gnmi.GNMIClient
	ctx    context.Context
	close  func()
}

// OpenGNMI uses the TLS enrollment for device. The first Get establishes the
// authenticated connection. The reader offers only the Get RPC.
func (v *Verifier) OpenGNMI(ctx context.Context, device intent.ResourceID, auth GNMIAuthentication) (*GNMIReader, error) {
	session, err := v.openGNMI(ctx, device, auth)
	if err != nil {
		return nil, err
	}
	return &GNMIReader{session}, nil
}

func (v *Verifier) openGNMI(ctx context.Context, device intent.ResourceID, auth GNMIAuthentication) (*gnmiSession, error) {
	target, ok := v.tls[device]
	if !ok {
		return nil, ErrUnauthorized
	}
	digest, hasPrefix := strings.CutPrefix(auth.Fingerprint, "sha256:")
	fingerprint, err := hex.DecodeString(digest)
	if !hasPrefix || err != nil || len(fingerprint) != sha256.Size || digest != strings.ToLower(digest) ||
		!validIdentity(auth.User) || auth.CredentialRef.Validate() != nil || v.resolver == nil {
		return nil, ErrInvalidEnrollment
	}
	if err := ctx.Err(); err != nil {
		return nil, safeError(ctx, err)
	}
	config := target.config.Clone()
	config.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 || sha256.Sum256(state.PeerCertificates[0].Raw) != [sha256.Size]byte(fingerprint) {
			return ErrUntrusted
		}
		return nil
	}
	address := target.address.String()
	conn, err := grpc.NewClient("passthrough:///"+address,
		grpc.WithContextDialer(func(ctx context.Context, endpoint string) (net.Conn, error) {
			if endpoint != address {
				return nil, ErrUnauthorized
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", address)
		}),
		grpc.WithTransportCredentials(credentials.NewTLS(config)),
		grpc.WithPerRPCCredentials(gnmiCredentials{resolver: v.resolver, auth: auth}),
		grpc.WithNoProxy(),
		grpc.WithDisableServiceConfig(),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(1<<20)),
	)
	if err != nil {
		return nil, ErrConnection
	}
	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	closeConnection := sync.OnceFunc(func() { _ = conn.Close() })
	stop := context.AfterFunc(ctx, closeConnection)
	return &gnmiSession{client: gnmi.NewGNMIClient(conn), ctx: ctx, close: func() {
		stop()
		cancel()
		closeConnection()
	}}, nil
}

func (r *GNMIReader) Get(ctx context.Context, request *gnmi.GetRequest) (*gnmi.GetResponse, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, safeError(r.ctx, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	reply, err := r.client.Get(ctx, request)
	if err == nil {
		return reply, nil
	}
	if r.ctx.Err() != nil {
		return nil, safeError(r.ctx, r.ctx.Err())
	}
	switch status.Code(err) {
	case codes.NotFound:
		return nil, ErrGNMINotFound
	case codes.Canceled:
		return nil, context.Canceled
	case codes.DeadlineExceeded:
		return nil, ErrTimeout
	case codes.Unauthenticated:
		return nil, ErrCredential
	case codes.PermissionDenied:
		return nil, ErrUnauthorized
	default:
		return nil, ErrConnection
	}
}

func (r *GNMIReader) Close() error {
	r.close()
	return nil
}

type gnmiCredentials struct {
	resolver SecretResolver
	auth     GNMIAuthentication
}

func (c gnmiCredentials) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	secret, err := c.resolver.Resolve(ctx, c.auth.CredentialRef)
	if err != nil || secret.value == "" {
		return nil, status.Error(codes.Unauthenticated, ErrCredential.Error())
	}
	return map[string]string{"username": c.auth.User, "password": secret.value}, nil
}

func (gnmiCredentials) RequireTransportSecurity() bool { return true }
