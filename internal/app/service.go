// Package app contains the services called by NetState entry points.
package app

import (
	"context"

	"github.com/xmahdi1/netstate/internal/compiler"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/drivers/srlinux"
	"github.com/xmahdi1/netstate/internal/intent"
)

// Service implements application operations independently of CLI output.
type Service struct {
	version string
}

func New(version string) Service {
	return Service{version: version}
}

func (s Service) Version(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.version, nil
}

// Compile produces a provisional offline report without contacting devices.
func (s Service) Compile(ctx context.Context, manifest string, options compiler.Options) (compiler.Report, error) {
	registry, err := builtInDrivers()
	if err != nil {
		return compiler.Report{}, err
	}
	return compiler.Compile(ctx, registry, manifest, options), nil
}

const ValidationVersion = "netstate.io/validate/v1alpha1"

type ValidationReport struct {
	APIVersion  string                `json:"apiVersion"`
	Valid       bool                  `json:"valid"`
	Diagnostics []compiler.Diagnostic `json:"diagnostics"`
}

func (s Service) Validate(ctx context.Context, manifest string) (ValidationReport, error) {
	_, report, err := s.InspectWorkspace(ctx, manifest)
	return report, err
}

// InspectWorkspace returns the same validation outcome as Validate and the
// canonical workspace when valid.
func (s Service) InspectWorkspace(ctx context.Context, manifest string) (intent.CanonicalWorkspace, ValidationReport, error) {
	stored, err := s.PrepareWorkspace(ctx, manifest)
	if err != nil {
		return intent.CanonicalWorkspace{}, ValidationReport{}, err
	}
	return stored.workspace.Desired, stored.Validation(), nil
}

// PreparedWorkspace holds an intent snapshot for later offline operations.
type PreparedWorkspace struct {
	workspace compiler.Workspace
	registry  driver.Registry
}

func (s Service) PrepareWorkspace(ctx context.Context, manifest string) (PreparedWorkspace, error) {
	registry, err := builtInDrivers()
	if err != nil {
		return PreparedWorkspace{}, err
	}
	return PreparedWorkspace{workspace: compiler.Prepare(ctx, registry, manifest), registry: registry}, nil
}

func (p PreparedWorkspace) Intent() intent.CanonicalWorkspace { return p.workspace.Desired }

func (p PreparedWorkspace) Validation() ValidationReport {
	diagnostics := p.workspace.Diagnostics
	return ValidationReport{APIVersion: ValidationVersion, Valid: len(diagnostics) == 0, Diagnostics: diagnostics}
}

func (p PreparedWorkspace) Compile(ctx context.Context, options compiler.Options) compiler.Report {
	return compiler.CompileWorkspace(ctx, p.registry, p.workspace, options)
}

type DriverProfile struct {
	ID           intent.DriverRef    `json:"id"`
	Capabilities []driver.Capability `json:"capabilities"`
}

func (s Service) DriverProfiles() ([]DriverProfile, error) {
	registry, err := builtInDrivers()
	if err != nil {
		return nil, err
	}
	ids := registry.IDs()
	profiles := make([]DriverProfile, 0, len(ids))
	for _, id := range ids {
		implementation, err := registry.Lookup(id)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, DriverProfile{
			ID: id, Capabilities: append([]driver.Capability{}, implementation.Capabilities().Entries...),
		})
	}
	return profiles, nil
}

func builtInDrivers() (driver.Registry, error) {
	return driver.NewRegistry(driver.Mock{}, linuxfrr.Driver{}, srlinux.Driver{})
}
