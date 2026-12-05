package transport_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type gnmiFixtureServer struct {
	gnmi.UnimplementedGNMIServer
	get func(context.Context, *gnmi.GetRequest) (*gnmi.GetResponse, error)
}

func (s gnmiFixtureServer) Get(ctx context.Context, req *gnmi.GetRequest) (*gnmi.GetResponse, error) {
	return s.get(ctx, req)
}

func TestGNMIEnrolledTLSAndReadAuthentication(t *testing.T) {
	cert, roots := tlsFixture(t)
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}})))
	var reads atomic.Int32
	gnmi.RegisterGNMIServer(server, gnmiFixtureServer{get: func(ctx context.Context, request *gnmi.GetRequest) (*gnmi.GetResponse, error) {
		reads.Add(1)
		if got := metadata.ValueFromIncomingContext(ctx, "password"); len(got) != 1 || got[0] != fixturePassword {
			t.Error("fixture did not receive the enrolled credential")
		}
		switch request.GetType() {
		case gnmi.GetRequest_CONFIG:
			return &gnmi.GetResponse{}, nil
		case gnmi.GetRequest_STATE:
			return nil, status.Error(codes.NotFound, fixturePassword)
		default:
			return nil, status.Error(codes.PermissionDenied, fixturePassword)
		}
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	defer func() {
		server.Stop()
		<-done
	}()

	var resolutions atomic.Int32
	resolver := resolverFunc(func(_ context.Context, ref intent.CredentialRef) (transport.Secret, error) {
		resolutions.Add(1)
		if ref != reference {
			t.Error("resolved a credential outside enrollment")
		}
		return transport.NewSecret(fixturePassword), nil
	})
	v := newVerifier(t, nil, []transport.TLSEnrollment{{
		Endpoint:   transport.Endpoint{Device: device, Address: listener.Addr().(*net.TCPAddr).AddrPort()},
		ServerName: "lab.example", Roots: roots,
	}}, resolver, 2*time.Second)
	auth := transport.GNMIAuthentication{
		User: "lab-reader", CredentialRef: reference, Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256(cert.Certificate[0])),
	}
	wrong := auth
	wrong.Fingerprint = fmt.Sprintf("sha256:%064x", 1)
	r, err := v.OpenGNMI(t.Context(), device, wrong)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Get(t.Context(), &gnmi.GetRequest{Type: gnmi.GetRequest_CONFIG})
	r.Close()
	if !errors.Is(err, transport.ErrConnection) || reads.Load() != 0 || resolutions.Load() != 0 {
		t.Fatalf("mismatched certificate allowed a read or resolved a credential: %v", err)
	}
	if _, err := v.OpenGNMI(t.Context(), intent.ResourceID{}, auth); !errors.Is(err, transport.ErrUnauthorized) {
		t.Fatalf("unenrolled device got %v, want unauthorized", err)
	}
	r, err = v.OpenGNMI(t.Context(), device, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, test := range []struct {
		kind gnmi.GetRequest_DataType
		err  error
	}{
		{gnmi.GetRequest_CONFIG, nil},
		{gnmi.GetRequest_STATE, transport.ErrGNMINotFound},
		{gnmi.GetRequest_ALL, transport.ErrUnauthorized},
	} {
		if _, err := r.Get(t.Context(), &gnmi.GetRequest{Type: test.kind}); !errors.Is(err, test.err) {
			t.Errorf("Get(%v) got %v, want %v", test.kind, err, test.err)
		}
	}
}
