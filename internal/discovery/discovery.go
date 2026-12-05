// Package discovery coordinates authorized, read-only observations.
package discovery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var (
	ErrInvalidEnrollment  = errors.New("invalid discovery enrollment")
	ErrDenied             = errors.New("discovery is not authorized for this target and scope")
	ErrIdentityMismatch   = errors.New("discovery identity or profile does not match enrollment")
	ErrReadFailed         = errors.New("device discovery read failed")
	ErrInvalidObservation = errors.New("driver returned an invalid observation")
)

type Identity struct {
	Fingerprint string
	Platform    driver.Platform
	OSRelease   driver.OSRelease
}

// ReadSession belongs to one verified target and uses read-only credentials.
// Implementations honor the supplied context and Close interrupts pending I/O.
type ReadSession interface {
	Identity(context.Context) (Identity, error)
	ReadResource(context.Context, intent.ResourceID, []intent.ManagedField) ([]byte, error)
	Close() error
}

// Opener uses trusted enrollment and authenticates the peer before returning a
// session. It does not derive addresses or credentials from discovery input.
type Opener interface {
	OpenReadOnly(context.Context, driver.Target) (ReadSession, error)
}

type Enrollment struct {
	Target      driver.Target
	Fingerprint string
	Scope       []intent.ManagedResourceFields
}

type enrolledTarget struct {
	identity Identity
	scope    map[fieldKey]struct{}
	observer driver.Observer
}

type Service struct {
	targets map[driver.Target]enrolledTarget
	opener  Opener
	timeout time.Duration
}

func New(registry driver.Registry, inventory []intent.CanonicalDevice, enrollments []Enrollment, opener Opener, timeout time.Duration) (*Service, error) {
	if opener == nil || timeout <= 0 {
		return nil, ErrInvalidEnrollment
	}
	devices := make(map[intent.ResourceID]intent.DriverRef, len(inventory))
	for _, device := range inventory {
		if _, exists := devices[device.ID]; exists {
			return nil, ErrInvalidEnrollment
		}
		devices[device.ID] = device.Driver
	}
	service := &Service{opener: opener, timeout: timeout, targets: make(map[driver.Target]enrolledTarget, len(enrollments))}
	for _, enrollment := range enrollments {
		target := enrollment.Target
		id, exists := devices[target.Device]
		if !exists || target.Device.Kind != intent.DeviceKind || !target.Device.Workspace.Valid() ||
			!target.Device.Name.Valid() || target.Capability.Operation != driver.OperationDiscover ||
			(target.Device.Scope != "" && !target.Device.Scope.Valid()) || strings.TrimSpace(enrollment.Fingerprint) == "" {
			return nil, ErrInvalidEnrollment
		}
		if _, duplicate := service.targets[target]; duplicate {
			return nil, ErrInvalidEnrollment
		}
		fields, err := scopeFields(target.Device, enrollment.Scope)
		if err != nil {
			return nil, ErrInvalidEnrollment
		}
		implementation, err := registry.Lookup(id)
		if err != nil {
			return nil, err
		}
		if err := implementation.Capabilities().Require(target.Capability); err != nil {
			return nil, err
		}
		observer, ok := implementation.(driver.Observer)
		if !ok {
			return nil, driver.ErrIncompleteDriver
		}
		service.targets[target] = enrolledTarget{
			identity: Identity{enrollment.Fingerprint, target.Capability.Platform, target.Capability.OSRelease},
			scope:    fields,
			observer: observer,
		}
	}
	return service, nil
}

// Discover observes one explicitly enrolled inventory target and field scope.
func (s *Service) Discover(ctx context.Context, request driver.ObservationRequest) (driver.Observation, error) {
	enrolled, allowed := s.targets[request.Target]
	if !allowed {
		return driver.Observation{}, ErrDenied
	}
	fields, err := scopeFields(request.Target.Device, request.Scope)
	if err != nil {
		return driver.Observation{}, err
	}
	for field := range fields {
		if _, allowed := enrolled.scope[field]; !allowed {
			return driver.Observation{}, ErrDenied
		}
	}

	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return driver.Observation{}, err
	}
	session, err := s.opener.OpenReadOnly(ctx, request.Target)
	if err != nil {
		if session != nil {
			_ = session.Close()
		}
		return driver.Observation{}, readError(ctx, err)
	}
	if session == nil {
		return driver.Observation{}, ErrReadFailed
	}
	closeSession := sync.OnceFunc(func() { _ = session.Close() })
	stop := context.AfterFunc(ctx, closeSession)
	defer closeSession()
	defer stop()

	identity, err := session.Identity(ctx)
	if err != nil {
		return driver.Observation{}, readError(ctx, err)
	}
	if identity != enrolled.identity {
		return driver.Observation{}, ErrIdentityMismatch
	}
	if err := ctx.Err(); err != nil {
		return driver.Observation{}, err
	}
	reader := scopedReader{ctx: ctx, read: session.ReadResource, resources: make(map[intent.ResourceID][]intent.ManagedField)}
	request.Scope = slices.Clone(request.Scope)
	for i := range request.Scope {
		scope := &request.Scope[i]
		scope.Fields = slices.Clone(scope.Fields)
		reader.resources[scope.Resource] = append(reader.resources[scope.Resource], scope.Fields...)
	}
	for _, resourceFields := range reader.resources {
		slices.Sort(resourceFields)
	}
	observation, err := enrolled.observer.Observe(ctx, request, reader)
	if err != nil {
		return driver.Observation{}, readError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return driver.Observation{}, err
	}
	return completeObservation(request.Target, identity.Fingerprint, fields, observation)
}

// A concrete wrapper exposes only the permitted method, even if the session
// implementation has additional methods.
type scopedReader struct {
	ctx       context.Context
	read      func(context.Context, intent.ResourceID, []intent.ManagedField) ([]byte, error)
	resources map[intent.ResourceID][]intent.ManagedField
}

func (r scopedReader) ReadResource(resource intent.ResourceID) ([]byte, error) {
	fields, allowed := r.resources[resource]
	if !allowed {
		return nil, ErrDenied
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	data, err := r.read(r.ctx, resource, slices.Clone(fields))
	if err != nil {
		return nil, readError(r.ctx, err)
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}

func readError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, safe := range []error{context.Canceled, context.DeadlineExceeded, ErrDenied, ErrIdentityMismatch,
		ErrInvalidObservation, driver.ErrUnknownState, driver.ErrUnsupportedFeature} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return ErrReadFailed
}
