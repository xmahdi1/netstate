package discovery_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

const fixtureDriver = intent.DriverRef("example.discovery")

func resource(kind intent.Kind, name intent.Name) intent.ResourceID {
	return intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: kind, Name: name}}
}

var (
	device = resource(intent.DeviceKind, "edge")
	port   = resource(intent.InterfaceKind, "uplink")
	other  = resource(intent.InterfaceKind, "other")
	target = driver.Target{
		Device: device,
		Capability: driver.CapabilityRequest{
			Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-read",
			Operation: driver.OperationDiscover, Feature: driver.FeatureInterface, Mode: intent.ModeScoped,
		},
	}
	identity = discovery.Identity{Fingerprint: "fixture-device", Platform: "fixture", OSRelease: "fixture-v1"}
)

type observerFunc func(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error)

func (observerFunc) ID() intent.DriverRef { return fixtureDriver }

func (observerFunc) Capabilities() driver.Capabilities {
	return driver.Capabilities{Entries: []driver.Capability{{
		CapabilityRequest: target.Capability, Evidence: driver.EvidenceLab, EvidenceRef: "test-only discovery fixture",
	}}}
}

func (f observerFunc) Observe(ctx context.Context, request driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
	return f(ctx, request, reader)
}

type openerFunc func(context.Context, driver.Target) (discovery.ReadSession, error)

func (f openerFunc) OpenReadOnly(ctx context.Context, target driver.Target) (discovery.ReadSession, error) {
	return f(ctx, target)
}

type mockSession struct {
	t        *testing.T
	identity discovery.Identity
	read     func(context.Context, intent.ResourceID, []intent.ManagedField) ([]byte, error)
	closes   atomic.Int32
	writes   atomic.Int32
}

func (s *mockSession) Identity(context.Context) (discovery.Identity, error) { return s.identity, nil }

func (s *mockSession) ReadResource(ctx context.Context, id intent.ResourceID, fields []intent.ManagedField) ([]byte, error) {
	if s.read == nil {
		s.t.Error("unexpected native read")
		return nil, errors.New("unexpected read")
	}
	return s.read(ctx, id, fields)
}

func (s *mockSession) WriteResource(intent.ResourceID, []byte) error {
	s.writes.Add(1)
	s.t.Error("attempted a write through discovery")
	return errors.New("unexpected write")
}

func (s *mockSession) Close() error {
	s.closes.Add(1)
	return nil
}

func request(fields ...intent.ManagedField) driver.ObservationRequest {
	return driver.ObservationRequest{Target: target, Scope: []intent.ManagedResourceFields{{
		Device: device, Resource: port, Fields: fields,
	}}}
}

func newService(t *testing.T, observer observerFunc, opener openerFunc, timeout time.Duration) *discovery.Service {
	t.Helper()
	registry, err := driver.NewRegistry(observer)
	if err != nil {
		t.Fatal(err)
	}
	inventory := []intent.CanonicalDevice{{ID: device, Driver: fixtureDriver}, {ID: resource(intent.DeviceKind, "spare"), Driver: fixtureDriver}}
	service, err := discovery.New(registry, inventory, []discovery.Enrollment{{
		Target: target, Fingerprint: identity.Fingerprint, Scope: request("admin-state", "description", "mtu").Scope,
	}}, opener, timeout)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func sessionOpener(t *testing.T, session *mockSession) openerFunc {
	t.Helper()
	return func(ctx context.Context, got driver.Target) (discovery.ReadSession, error) {
		if got != target {
			t.Errorf("opened a different target: %+v", got)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("session opened without a deadline")
		}
		return session, nil
	}
}

func TestScopedObservationHasReadOnlyTransportAndUnknownOmissions(t *testing.T) {
	session := &mockSession{t: t, identity: identity, read: func(_ context.Context, id intent.ResourceID, fields []intent.ManagedField) ([]byte, error) {
		want := []intent.ManagedField{"admin-state", "description", "mtu"}
		if id != port || !reflect.DeepEqual(fields, want) {
			t.Fatalf("read request = %v, %v", id, fields)
		}
		return []byte("1500"), nil
	}}
	service := newService(t, func(_ context.Context, req driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
		if writer, ok := reader.(interface {
			WriteResource(intent.ResourceID, []byte) error
		}); ok {
			return driver.Observation{}, writer.WriteResource(port, []byte("fixture"))
		}
		if _, err := reader.ReadResource(other); !errors.Is(err, discovery.ErrDenied) {
			t.Fatalf("unapproved resource read: %v", err)
		}
		value, err := reader.ReadResource(port)
		if err != nil {
			return driver.Observation{}, err
		}
		req.Scope[0].Fields[0] = "changed"
		return driver.Observation{Complete: true, Fields: []driver.ObservedField{
			{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: value},
			{Resource: port, Field: "description", State: intent.ObservationAbsent},
		}}, nil
	}, sessionOpener(t, session), time.Second)
	input := request("mtu", "description", "admin-state")
	got, err := service.Discover(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	want := []driver.ObservedField{
		{Resource: port, Field: "admin-state", State: intent.ObservationUnknown},
		{Resource: port, Field: "description", State: intent.ObservationAbsent},
		{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: []byte("1500")},
	}
	if got.Complete || !reflect.DeepEqual(got.Fields, want) || got.Device != device ||
		got.Fingerprint != identity.Fingerprint || got.Capability != target.Capability || got.ObservedAt.IsZero() {
		t.Errorf("unexpected observation: %+v", got)
	}
	if input.Scope[0].Fields[0] != "mtu" || session.closes.Load() != 1 || session.writes.Load() != 0 {
		t.Error("discovery changed the request, leaked the session, or attempted a write")
	}
}

func TestDenialsNeverOpenTransport(t *testing.T) {
	service := newService(t, func(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error) {
		t.Fatal("ran observer for denied request")
		return driver.Observation{}, nil
	}, func(context.Context, driver.Target) (discovery.ReadSession, error) {
		t.Fatal("opened transport for denied request")
		return nil, nil
	}, time.Second)
	for _, test := range []struct {
		name   string
		change func(*driver.ObservationRequest)
	}{
		{"unenrolled device", func(r *driver.ObservationRequest) { r.Target.Device.Name = "spare" }},
		{"other workspace", func(r *driver.ObservationRequest) { r.Target.Device.Workspace = "other" }},
		{"write operation", func(r *driver.ObservationRequest) { r.Target.Capability.Operation = driver.OperationApply }},
		{"different release", func(r *driver.ObservationRequest) { r.Target.Capability.OSRelease = "fixture-v2" }},
		{"unapproved field", func(r *driver.ObservationRequest) { r.Scope[0].Fields[0] = "other" }},
		{"unapproved resource", func(r *driver.ObservationRequest) { r.Scope[0].Resource = other }},
		{"empty scope", func(r *driver.ObservationRequest) { r.Scope = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := request("mtu")
			test.change(&input)
			if _, err := service.Discover(t.Context(), input); !errors.Is(err, discovery.ErrDenied) {
				t.Fatalf("got %v, want denied", err)
			}
		})
	}
}

func TestConfirmedAbsenceIsComplete(t *testing.T) {
	session := &mockSession{t: t, identity: identity}
	service := newService(t, func(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error) {
		return driver.Observation{Fields: []driver.ObservedField{
			{Resource: port, Field: "description", State: intent.ObservationAbsent},
		}}, nil
	}, sessionOpener(t, session), time.Second)
	got, err := service.Discover(t.Context(), request("description"))
	if err != nil || !got.Complete || len(got.Fields) != 1 || got.Fields[0].State != intent.ObservationAbsent {
		t.Fatalf("got %+v and %v, want complete observation of confirmed absence", got, err)
	}
}

func TestDiscoveryRejectsIdentityAndReleaseMismatch(t *testing.T) {
	for _, wrong := range []discovery.Identity{
		{Fingerprint: "other", Platform: identity.Platform, OSRelease: identity.OSRelease},
		{Fingerprint: identity.Fingerprint, Platform: identity.Platform, OSRelease: "fixture-v2"},
	} {
		session := &mockSession{t: t, identity: wrong}
		service := newService(t, func(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error) {
			t.Fatal("read proceeded before identity verification")
			return driver.Observation{}, nil
		}, sessionOpener(t, session), time.Second)
		if _, err := service.Discover(t.Context(), request("mtu")); !errors.Is(err, discovery.ErrIdentityMismatch) {
			t.Fatalf("got %v, want identity mismatch", err)
		}
		if session.closes.Load() != 1 {
			t.Fatal("session was not closed")
		}
	}
}

func TestDiscoveryDeadlineClosesSession(t *testing.T) {
	session := &mockSession{t: t, identity: identity, read: func(ctx context.Context, _ intent.ResourceID, _ []intent.ManagedField) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	service := newService(t, func(_ context.Context, _ driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
		_, err := reader.ReadResource(port)
		return driver.Observation{}, err
	}, sessionOpener(t, session), 50*time.Millisecond)
	if _, err := service.Discover(t.Context(), request("mtu")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want deadline", err)
	}
	if session.closes.Load() != 1 {
		t.Fatal("session was not closed exactly once")
	}
}

func TestRejectedObservationsAndRedactedFailures(t *testing.T) {
	for _, test := range []struct {
		name string
		data []driver.ObservedField
		fail error
		want error
	}{
		{"out of scope", []driver.ObservedField{{Resource: other, Field: "mtu"}}, nil, discovery.ErrInvalidObservation},
		{"bad value", []driver.ObservedField{{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: []byte("not JSON")}}, nil, discovery.ErrInvalidObservation},
		{"value for absence", []driver.ObservedField{{Resource: port, Field: "mtu", State: intent.ObservationAbsent, Value: []byte("1500")}}, nil, discovery.ErrInvalidObservation},
		{"unknown state", nil, driver.ErrUnknownState, driver.ErrUnknownState},
		{"sensitive failure", nil, errors.New("fixture secret"), discovery.ErrReadFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := &mockSession{t: t, identity: identity}
			service := newService(t, func(context.Context, driver.ObservationRequest, driver.ObservationReader) (driver.Observation, error) {
				return driver.Observation{Fields: test.data}, test.fail
			}, sessionOpener(t, session), time.Second)
			got, err := service.Discover(t.Context(), request("mtu"))
			if !errors.Is(err, test.want) || strings.Contains(err.Error(), "fixture secret") || len(got.Fields) != 0 {
				t.Fatalf("got %+v and %v, want %v", got, err, test.want)
			}
		})
	}
}
