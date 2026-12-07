package transport_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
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
	"google.golang.org/protobuf/proto"
)

const writeRef intent.CredentialRef = "secret://lab/edge-write"

type gnmiWriteServer struct {
	gnmi.UnimplementedGNMIServer
	set func(context.Context, *gnmi.SetRequest) (*gnmi.SetResponse, error)
}

func (s gnmiWriteServer) Set(ctx context.Context, req *gnmi.SetRequest) (*gnmi.SetResponse, error) {
	return s.set(ctx, req)
}

func TestGNMIWriteRequiresSeparateIdentityAndExactScope(t *testing.T) {
	path := writeFixturePath("admin-state")
	remove := writeFixturePath("description")
	v, auth, calls, resolutions, _ := writeFixture(t, func(request *gnmi.SetRequest) (*gnmi.SetResponse, error) {
		if len(request.Update) != 1 || len(request.Delete) != 1 ||
			!proto.Equal(request.Update[0].Path, path) || !proto.Equal(request.Delete[0], remove) ||
			string(request.Update[0].Val.GetJsonIetfVal()) != "\"enable\"" {
			t.Errorf("unexpected Set transaction: %v", request)
		}
		return &gnmi.SetResponse{Prefix: &gnmi.Path{Elem: path.Elem[:1]}, Response: []*gnmi.UpdateResult{
			{Path: &gnmi.Path{Elem: remove.Elem[1:]}, Op: gnmi.UpdateResult_DELETE},
			{Path: &gnmi.Path{Elem: path.Elem[1:]}, Op: gnmi.UpdateResult_UPDATE},
		}}, nil
	})
	scope := []transport.GNMIWriteScope{{Path: proto.CloneOf(path), Update: true}, {Path: remove, Delete: true}}
	for _, mutate := range []func(*transport.GNMIWriteAuthentication){
		func(a *transport.GNMIWriteAuthentication) { a.User = a.ReadAccount.User },
		func(a *transport.GNMIWriteAuthentication) { a.CredentialRef = a.ReadAccount.CredentialRef },
	} {
		invalid := auth
		mutate(&invalid)
		if _, err := v.OpenGNMIWriter(t.Context(), device, invalid, scope); !errors.Is(err, transport.ErrInvalidEnrollment) {
			t.Fatalf("shared credential was allowed: %v", err)
		}
	}
	wildcard := writeFixturePath("admin-state")
	wildcard.Elem[0].Key["name"] = "*"
	if _, err := v.OpenGNMIWriter(t.Context(), device, auth, []transport.GNMIWriteScope{{Path: wildcard, Update: true}}); !errors.Is(err, transport.ErrInvalidEnrollment) {
		t.Fatalf("wildcard path enrollment returned %v", err)
	}
	if _, err := v.OpenGNMIWriter(t.Context(), intent.ResourceID{}, auth, scope); !errors.Is(err, transport.ErrUnauthorized) {
		t.Fatalf("unenrolled device returned %v", err)
	}
	wrong := auth
	wrong.ReadAccount.Fingerprint = fmt.Sprintf("sha256:%064x", 1)
	writer, err := v.OpenGNMIWriter(t.Context(), device, wrong, scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Set(t.Context(), updateFixture(path)); !errors.Is(err, transport.ErrGNMISetUnknown) {
		t.Fatalf("wrong pin returned %v", err)
	}
	if calls.Load() != 0 || resolutions.Load() != 0 {
		t.Fatal("wrong pin reached Set handler or resolved credentials")
	}

	writer, err = v.OpenGNMIWriter(t.Context(), device, auth, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	scope[0].Path.Elem[1].Name = "mtu"
	scope[0].Update = false
	for _, request := range []*gnmi.SetRequest{
		nil,
		{},
		{Delete: []*gnmi.Path{{}}},
		{Delete: []*gnmi.Path{path}},
		{Update: updateFixture(wildcard).Update},
		{Update: updateFixture(writeFixturePath("mtu")).Update},
		{Prefix: &gnmi.Path{Elem: path.Elem[:1]}, Update: updateFixture(path).Update},
		{Prefix: &gnmi.Path{Target: "other"}, Update: updateFixture(path).Update},
		{Replace: updateFixture(path).Update},
		{UnionReplace: updateFixture(path).Update},
		{Update: []*gnmi.Update{updateFixture(path).Update[0], updateFixture(path).Update[0]}},
	} {
		if err := writer.Set(t.Context(), request); !errors.Is(err, transport.ErrGNMISetRejected) {
			t.Fatalf("unscoped transaction accepted: %v, %v", request, err)
		}
	}
	if calls.Load() != 0 || resolutions.Load() != 0 {
		t.Fatal("an invalid transaction reached the device or resolved a credential")
	}

	transaction := updateFixture(path)
	transaction.Delete = []*gnmi.Path{remove}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- writer.Set(t.Context(), transaction) }()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, transport.ErrGNMISetUsed) || calls.Load() != 1 || resolutions.Load() != 1 {
		t.Fatalf("Set returned %v and %v with %d calls and %d resolutions", first, second, calls.Load(), resolutions.Load())
	}
}

func TestGNMISetOutcomesAreRedactedAndNeverRetried(t *testing.T) {
	path := writeFixturePath("admin-state")
	for _, test := range []struct {
		name      string
		reply     *gnmi.SetResponse
		status    codes.Code
		wantError error
	}{
		{"permission refused", nil, codes.PermissionDenied, transport.ErrGNMISetRejected},
		{"transaction rejected", nil, codes.Aborted, transport.ErrGNMISetRejected},
		{"reply lost", nil, codes.Unavailable, transport.ErrGNMISetUnknown},
		{"deadline", nil, codes.DeadlineExceeded, transport.ErrGNMISetUnknown},
		{"unconfirmed paths", &gnmi.SetResponse{}, codes.OK, transport.ErrGNMISetUnknown},
		{"different path", &gnmi.SetResponse{Response: []*gnmi.UpdateResult{{Op: gnmi.UpdateResult_UPDATE, Path: writeFixturePath("mtu")}}}, codes.OK, transport.ErrGNMISetUnknown},
		{"wrong operation", &gnmi.SetResponse{Response: []*gnmi.UpdateResult{{Op: gnmi.UpdateResult_DELETE, Path: path}}}, codes.OK, transport.ErrGNMISetUnknown},
		{"embedded error", &gnmi.SetResponse{Response: []*gnmi.UpdateResult{{
			Op: gnmi.UpdateResult_UPDATE, Path: path, Message: &gnmi.Error{Code: 1, Message: fixturePassword},
		}}}, codes.OK, transport.ErrGNMISetUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			v, auth, calls, _, _ := writeFixture(t, func(_ *gnmi.SetRequest) (*gnmi.SetResponse, error) {
				if test.status != codes.OK {
					return nil, status.Error(test.status, fixturePassword)
				}
				return test.reply, nil
			})
			writer, err := v.OpenGNMIWriter(t.Context(), device, auth, []transport.GNMIWriteScope{{Path: path, Update: true}})
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			if err := writer.Set(t.Context(), updateFixture(path)); !errors.Is(err, test.wantError) || strings.Contains(err.Error(), fixturePassword) {
				t.Fatalf("Set returned %v, want %v", err, test.wantError)
			}
			if err := writer.Set(t.Context(), updateFixture(path)); !errors.Is(err, transport.ErrGNMISetUsed) || calls.Load() != 1 {
				t.Fatalf("write session could be reused: %v, %d calls", err, calls.Load())
			}
		})
	}
}

func TestGNMISetConnectionLostAfterDispatch(t *testing.T) {
	path := writeFixturePath("admin-state")
	received := make(chan *gnmi.SetRequest, 1)
	reply := make(chan struct{})
	v, auth, calls, resolutions, disconnect := writeFixture(t, func(request *gnmi.SetRequest) (*gnmi.SetResponse, error) {
		select {
		case received <- request:
		default:
		}
		<-reply
		return &gnmi.SetResponse{Response: []*gnmi.UpdateResult{{Path: path, Op: gnmi.UpdateResult_UPDATE}}}, nil
	})
	defer close(reply)
	writer, err := v.OpenGNMIWriter(t.Context(), device, auth, []transport.GNMIWriteScope{{Path: path, Update: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	request := updateFixture(path)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- writer.Set(ctx, request) }()
	select {
	case actual := <-received:
		if !proto.Equal(request, actual) {
			t.Fatal("the server received a different mutation")
		}
	case err := <-result:
		t.Fatalf("the connection failed before dispatch: %v", err)
	case <-ctx.Done():
		t.Fatal("the mutation did not reach the server")
	}
	disconnect()
	select {
	case err := <-result:
		if !errors.Is(err, transport.ErrGNMISetUnknown) || errors.Is(err, transport.ErrTimeout) {
			t.Fatalf("lost response returned %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the client did not report the connection loss")
	}
	if err := writer.Set(ctx, request); !errors.Is(err, transport.ErrGNMISetUsed) || calls.Load() != 1 || resolutions.Load() != 1 {
		t.Fatalf("lost reply permitted another send: %v, %d calls, %d resolutions", err, calls.Load(), resolutions.Load())
	}
}

func TestGNMISetRefusesOverlappingAndUnboundedTransactions(t *testing.T) {
	path := writeFixturePath("admin-state")
	ancestor := &gnmi.Path{Elem: []*gnmi.PathElem{{Name: "interface"}}}
	v, auth, calls, resolutions, _ := writeFixture(t, func(_ *gnmi.SetRequest) (*gnmi.SetResponse, error) {
		return &gnmi.SetResponse{}, nil
	})
	writer, err := v.OpenGNMIWriter(t.Context(), device, auth, []transport.GNMIWriteScope{
		{Path: path, Update: true}, {Path: ancestor, Delete: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	overlap := updateFixture(path)
	overlap.Delete = []*gnmi.Path{ancestor}
	oversized := updateFixture(path)
	oversized.Update[0].Val.Value = &gnmi.TypedValue_JsonIetfVal{JsonIetfVal: []byte(strings.Repeat("x", 2<<20))}
	for _, request := range []*gnmi.SetRequest{overlap, oversized} {
		if err := writer.Set(t.Context(), request); !errors.Is(err, transport.ErrGNMISetRejected) {
			t.Fatalf("unsafe request returned %v", err)
		}
	}
	if calls.Load() != 0 || resolutions.Load() != 0 {
		t.Fatal("unsafe Set reached the network")
	}
}

func writeFixture(t *testing.T, respond func(*gnmi.SetRequest) (*gnmi.SetResponse, error)) (*transport.Verifier, transport.GNMIWriteAuthentication, *atomic.Int32, *atomic.Int32, func()) {
	t.Helper()
	cert, roots := tlsFixture(t)
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	calls, resolutions := new(atomic.Int32), new(atomic.Int32)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}})))
	gnmi.RegisterGNMIServer(server, gnmiWriteServer{set: func(ctx context.Context, request *gnmi.SetRequest) (*gnmi.SetResponse, error) {
		calls.Add(1)
		user := metadata.ValueFromIncomingContext(ctx, "username")
		password := metadata.ValueFromIncomingContext(ctx, "password")
		if len(user) != 1 || user[0] != "lab-writer" || len(password) != 1 || password[0] != fixturePassword {
			t.Error("Set did not use the separately enrolled write account")
		}
		return respond(request)
	}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	stop := func() {
		server.Stop()
		<-done
	}
	t.Cleanup(stop)
	resolver := resolverFunc(func(_ context.Context, ref intent.CredentialRef) (transport.Secret, error) {
		resolutions.Add(1)
		if ref != writeRef {
			t.Error("attempted to resolve a non-write credential")
		}
		return transport.NewSecret(fixturePassword), nil
	})
	v := newVerifier(t, nil, []transport.TLSEnrollment{{
		Endpoint:   transport.Endpoint{Device: device, Address: listener.Addr().(*net.TCPAddr).AddrPort()},
		ServerName: "lab.example", Roots: roots,
	}}, resolver, 3*time.Second)
	auth := transport.GNMIWriteAuthentication{
		User: "lab-writer", CredentialRef: writeRef, ReadAccount: transport.GNMIAuthentication{
			User: "lab-reader", CredentialRef: reference, Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256(cert.Certificate[0])),
		},
	}
	return v, auth, calls, resolutions, stop
}

func writeFixturePath(leaf string) *gnmi.Path {
	return &gnmi.Path{Elem: []*gnmi.PathElem{
		{Name: "interface", Key: map[string]string{"name": "ethernet-1/1"}},
		{Name: leaf},
	}}
}

func updateFixture(path *gnmi.Path) *gnmi.SetRequest {
	return &gnmi.SetRequest{Update: []*gnmi.Update{{
		Path: path, Val: &gnmi.TypedValue{Value: &gnmi.TypedValue_JsonIetfVal{JsonIetfVal: []byte("\"enable\"")}},
	}}}
}
