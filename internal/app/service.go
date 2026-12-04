// Package app contains the services called by NetState entry points.
package app

import (
	"context"

	"github.com/xmahdi1/netstate/internal/compiler"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/drivers/srlinux"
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
	registry, err := builtInDrivers()
	if err != nil {
		return ValidationReport{}, err
	}
	diagnostics := compiler.Validate(ctx, registry, manifest)
	return ValidationReport{APIVersion: ValidationVersion, Valid: len(diagnostics) == 0, Diagnostics: diagnostics}, nil
}

func builtInDrivers() (driver.Registry, error) {
	return driver.NewRegistry(driver.Mock{}, linuxfrr.Driver{}, srlinux.Driver{})
}
