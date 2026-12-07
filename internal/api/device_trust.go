package api

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

var ErrInvalidDeviceTrust = errors.New("invalid API device enrollment")

// DeviceRef is the device selector accepted from API clients.
type DeviceRef struct {
	Name  intent.Name `json:"name"`
	Scope intent.Name `json:"scope,omitempty"`
}

// WorkspaceTrust comes from the operator, independently of uploaded intent.
type WorkspaceTrust struct {
	WorkspaceID   string
	WorkspaceName intent.Name
	Allowed       []netip.Prefix
	SSH           []transport.SSHEnrollment
	TLS           []transport.TLSEnrollment
	Secrets       transport.SecretResolver
}

type trustedWorkspace struct {
	name     intent.Name
	verifier *transport.Verifier
}

// DeviceTrust limits device connections to exact addresses and identity pins
// configured for the authorized workspace.
type DeviceTrust struct {
	workspaces map[string]trustedWorkspace
}

func NewDeviceTrust(config []WorkspaceTrust, timeout time.Duration) (*DeviceTrust, error) {
	if timeout <= 0 {
		return nil, ErrInvalidDeviceTrust
	}
	registry := &DeviceTrust{workspaces: make(map[string]trustedWorkspace, len(config))}
	for _, enrollment := range config {
		if !validWorkspaceID(enrollment.WorkspaceID) || !enrollment.WorkspaceName.Valid() {
			return nil, ErrInvalidDeviceTrust
		}
		if _, exists := registry.workspaces[enrollment.WorkspaceID]; exists {
			return nil, ErrInvalidDeviceTrust
		}
		for _, prefix := range enrollment.Allowed {
			if !prefix.IsValid() || prefix != prefix.Masked() || prefix.Addr().Is4In6() {
				return nil, ErrInvalidDeviceTrust
			}
		}
		for _, ssh := range enrollment.SSH {
			if !allowedEndpoint(enrollment, ssh.Endpoint) {
				return nil, ErrInvalidDeviceTrust
			}
		}
		for _, tls := range enrollment.TLS {
			if !allowedEndpoint(enrollment, tls.Endpoint) {
				return nil, ErrInvalidDeviceTrust
			}
		}
		verifier, err := transport.NewVerifier(enrollment.SSH, enrollment.TLS, enrollment.Secrets, timeout)
		if err != nil {
			return nil, ErrInvalidDeviceTrust
		}
		registry.workspaces[enrollment.WorkspaceID] = trustedWorkspace{name: enrollment.WorkspaceName, verifier: verifier}
	}
	return registry, nil
}

func allowedEndpoint(config WorkspaceTrust, endpoint transport.Endpoint) bool {
	device := endpoint.Device
	ref := DeviceRef{Name: device.Name, Scope: device.Scope}
	address := endpoint.Address.Addr().Unmap()
	return device.Workspace == config.WorkspaceName && device.Kind == intent.DeviceKind && ref.valid() &&
		address.IsGlobalUnicast() && address.Zone() == "" && slices.ContainsFunc(config.Allowed, func(prefix netip.Prefix) bool {
		return prefix.Contains(address)
	})
}

func (r DeviceRef) valid() bool {
	return r.Name.Valid() && (r.Scope == "" || r.Scope.Valid())
}

// OpenSSH uses the request's verified workspace and an enrolled SSH target.
func (d *DeviceTrust) OpenSSH(ctx context.Context, ref DeviceRef) (*transport.Session, error) {
	target, verifier, err := d.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	return verifier.OpenSSH(ctx, target)
}

// OpenTLS uses the request's verified workspace and an enrolled TLS target.
func (d *DeviceTrust) OpenTLS(ctx context.Context, ref DeviceRef) (*transport.Session, error) {
	target, verifier, err := d.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	return verifier.OpenTLS(ctx, target)
}

func (d *DeviceTrust) resolve(ctx context.Context, ref DeviceRef) (intent.ResourceID, *transport.Verifier, error) {
	request, _ := ctx.Value(requestKey{}).(requestIdentity)
	workspace, found := d.workspaces[request.workspace]
	if !found || !request.principal.Allows(DeviceDiscover, request.workspace) || !ref.valid() {
		return intent.ResourceID{}, nil, transport.ErrUnauthorized
	}
	device := intent.ResourceID{Workspace: workspace.name,
		ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: ref.Name, Scope: ref.Scope}}
	return device, workspace.verifier, nil
}
