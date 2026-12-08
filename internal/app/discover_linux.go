package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/netip"
	"os"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

const labEnrollmentVersion = "netstate.io/lab-enrollment/v1alpha1"

type labEnrollment struct {
	APIVersion  string                `json:"apiVersion"`
	Workspace   intent.Name           `json:"workspace"`
	Target      intent.NamedReference `json:"target"`
	Fingerprint string                `json:"fingerprint"`
	Feature     driver.Feature        `json:"feature"`
	Resources   []labResource         `json:"resources"`
	FRR         *labFRRPeer           `json:"frr,omitempty"`
}

type labResource struct {
	intent.NamedReference
	Fields []intent.ManagedField `json:"fields"`
	Prefix netip.Prefix          `json:"prefix,omitzero"`
}

type labFRRPeer struct {
	SocketDirectory string `json:"socketDirectory"`
	DaemonDirectory string `json:"daemonDirectory"`
	DaemonUID       uint32 `json:"daemonUid"`
}

type labOpener interface {
	discovery.Opener
	Target() driver.Target
}

// Discover only opens explicitly enrolled local lab readers. It stores one
// normalized snapshot and leaves device configuration and ownership alone.
func (s Service) Discover(ctx context.Context, request DiscoverRequest) (SnapshotView, error) {
	if err := ctx.Err(); err != nil {
		return SnapshotView{}, err
	}
	registry, err := builtInDrivers()
	if err != nil {
		return SnapshotView{}, err
	}
	desired, err := intent.LoadCanonicalWorkspace(request.Manifest, registry.ExtensionSchemas()...)
	if err != nil {
		return SnapshotView{}, err
	}
	enrollment, err := readLabEnrollment(request.Enrollment)
	if err != nil {
		return SnapshotView{}, err
	}
	device, err := enrolledLabDevice(desired, request.Target, enrollment)
	if err != nil {
		return SnapshotView{}, err
	}
	scope, prefixes, err := labScope(device, enrollment)
	if err != nil {
		return SnapshotView{}, err
	}
	opener, err := newLabOpener(device, enrollment, prefixes)
	if err != nil {
		return SnapshotView{}, err
	}
	bound := discovery.Enrollment{Target: opener.Target(), Fingerprint: enrollment.Fingerprint, Scope: scope}
	service, err := discovery.New(registry, desired.Devices, []discovery.Enrollment{bound}, opener, 10*time.Second)
	if err != nil {
		return SnapshotView{}, err
	}

	key, err := state.FileSnapshotKeys(request.KeyFile)(ctx, desired.ID.Name)
	if ctx.Err() != nil {
		return SnapshotView{}, ctx.Err()
	}
	if err != nil || key == ([32]byte{}) {
		return SnapshotView{}, state.ErrSnapshotKey
	}
	defer clear(key[:])
	observation, err := service.Discover(ctx, driver.ObservationRequest{Target: bound.Target, Scope: scope})
	if err != nil {
		return SnapshotView{}, err
	}
	store, err := state.Open(ctx, request.StateDir, desired.ID.Name)
	if err != nil {
		return SnapshotView{}, err
	}
	defer store.Close()

	id, err := store.SaveDiscoveredObservation(ctx, observation, func(context.Context, intent.Name) ([32]byte, error) { return key, nil })
	if err != nil {
		return SnapshotView{}, err
	}
	return snapshotView(id, observation), nil
}

func readLabEnrollment(path string) (labEnrollment, error) {
	const maxSize = 1 << 20
	info, err := os.Lstat(path)
	if err != nil {
		return labEnrollment{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return labEnrollment{}, errors.New("use a regular enrollment file that only its owner can write")
	}
	file, err := os.Open(path)
	if err != nil {
		return labEnrollment{}, err
	}
	defer file.Close()
	infoAfterOpen, err := file.Stat()
	if err != nil || !os.SameFile(info, infoAfterOpen) {
		return labEnrollment{}, discovery.ErrInvalidEnrollment
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return labEnrollment{}, err
	}
	var enrollment labEnrollment
	if len(raw) > maxSize || json.Unmarshal(raw, &enrollment, json.RejectUnknownMembers(true)) != nil ||
		enrollment.APIVersion != labEnrollmentVersion || !enrollment.Workspace.Valid() ||
		!enrollment.Target.Name.Valid() || (enrollment.Target.Scope != "" && !enrollment.Target.Scope.Valid()) ||
		enrollment.Fingerprint == "" || len(enrollment.Resources) == 0 {
		return labEnrollment{}, discovery.ErrInvalidEnrollment
	}
	switch enrollment.Feature {
	case driver.FeatureInterface:
		if enrollment.FRR != nil {
			return labEnrollment{}, discovery.ErrInvalidEnrollment
		}
	case driver.FeatureStaticRoute:
		if enrollment.FRR == nil {
			return labEnrollment{}, discovery.ErrInvalidEnrollment
		}
	default:
		return labEnrollment{}, discovery.ErrInvalidEnrollment
	}
	return enrollment, nil
}

// ValidateLabEnrollment checks a configured enrollment against a prepared
// workspace. Runtime checks still verify the namespace before accessing it.
func (p PreparedWorkspace) ValidateLabEnrollment(path string) error {
	enrollment, err := readLabEnrollment(path)
	if err != nil {
		return err
	}
	name := string(enrollment.Target.Name)
	if enrollment.Target.Scope != "" {
		name = string(enrollment.Target.Scope) + "/" + name
	}
	device, err := enrolledLabDevice(p.Intent(), name, enrollment)
	if err != nil {
		return err
	}
	_, prefixes, err := labScope(device, enrollment)
	if err != nil {
		return err
	}
	_, err = newLabOpener(device, enrollment, prefixes)
	return err
}

func enrolledLabDevice(workspace intent.CanonicalWorkspace, target string, enrollment labEnrollment) (intent.CanonicalDevice, error) {
	name := string(enrollment.Target.Name)
	if enrollment.Target.Scope != "" {
		name = string(enrollment.Target.Scope) + "/" + name
	}
	if enrollment.Workspace != workspace.ID.Name || target != name {
		return intent.CanonicalDevice{}, discovery.ErrDenied
	}
	for _, device := range workspace.Devices {
		if device.ID.Name == enrollment.Target.Name && device.ID.Scope == enrollment.Target.Scope && device.Driver == linuxfrr.ID {
			return device, nil
		}
	}
	return intent.CanonicalDevice{}, discovery.ErrDenied
}

func labScope(device intent.CanonicalDevice, enrollment labEnrollment) ([]intent.ManagedResourceFields, map[intent.ResourceID]netip.Prefix, error) {
	scope := make([]intent.ManagedResourceFields, 0, len(enrollment.Resources))
	prefixes := make(map[intent.ResourceID]netip.Prefix)
	for _, entry := range enrollment.Resources {
		resource := intent.ResourceID{Workspace: device.ID.Workspace, ResourceRef: intent.ResourceRef{
			Kind: intent.InterfaceKind, Scope: entry.Scope, Name: entry.Name,
		}}
		if !entry.Name.Valid() || (entry.Scope != "" && !entry.Scope.Valid()) {
			return nil, nil, discovery.ErrInvalidEnrollment
		}
		if enrollment.Feature == driver.FeatureInterface {
			if entry.Prefix.IsValid() || (entry.Scope != "" && entry.Scope != device.ID.Scope) ||
				!slices.ContainsFunc(device.Interfaces, func(binding intent.InterfaceBinding) bool {
					return binding.Name == entry.Name
				}) {
				return nil, nil, discovery.ErrDenied
			}
			resource.Scope = device.ID.Scope
		} else {
			resource.Kind = intent.StaticRouteKind
			if _, duplicate := prefixes[resource]; duplicate || !entry.Prefix.IsValid() {
				return nil, nil, discovery.ErrInvalidEnrollment
			}
			prefixes[resource] = entry.Prefix
		}
		for _, field := range entry.Fields {
			if !intent.SupportsManagedField(resource.Kind, field) {
				return nil, nil, discovery.ErrDenied
			}
		}
		scope = append(scope, intent.ManagedResourceFields{Device: device.ID, Resource: resource, Fields: entry.Fields})
	}
	return scope, prefixes, nil
}

func newLabOpener(device intent.CanonicalDevice, enrollment labEnrollment, prefixes map[intent.ResourceID]netip.Prefix) (labOpener, error) {
	if enrollment.Feature == driver.FeatureInterface {
		return linuxfrr.NewLocalInterfaceOpener(device, enrollment.Fingerprint, "/usr/sbin/ip")
	}
	return linuxfrr.NewLocalStaticRouteOpener(linuxfrr.LocalFRRTarget{
		Device: device, Fingerprint: enrollment.Fingerprint, Prefixes: prefixes,
		SocketDirectory: enrollment.FRR.SocketDirectory, DaemonDirectory: enrollment.FRR.DaemonDirectory,
		DaemonUID: enrollment.FRR.DaemonUID,
	})
}
