// Package driver defines the offline driver contract and registry.
package driver

import (
	"context"
	"fmt"

	"github.com/xmahdi1/netstate/internal/intent"
)

type Feature string

type Capabilities struct {
	Render []Feature
}

type Driver interface {
	ID() intent.DriverRef
	Capabilities() Capabilities
	Render(ctx context.Context, device intent.Name, feature Feature) (string, error)
}

type ErrorCode string

const (
	ErrUnsupportedFeature ErrorCode = "unsupported_feature"
	ErrUnknownState       ErrorCode = "unknown_state"
	ErrDuplicateDriver    ErrorCode = "duplicate_driver"
	ErrInvalidDriver      ErrorCode = "invalid_driver"
	ErrUnknownDriver      ErrorCode = "unknown_driver"
)

func (code ErrorCode) Error() string {
	return string(code)
}

// Registry holds the drivers supplied at construction time.
type Registry struct {
	drivers map[intent.DriverRef]Driver
}

func NewRegistry(drivers ...Driver) (Registry, error) {
	registered := make(map[intent.DriverRef]Driver, len(drivers))
	for _, driver := range drivers {
		if driver == nil {
			return Registry{}, fmt.Errorf("%w: nil driver", ErrInvalidDriver)
		}
		id := driver.ID()
		if id == "" {
			return Registry{}, fmt.Errorf("%w: missing ID", ErrInvalidDriver)
		}
		if _, exists := registered[id]; exists {
			return Registry{}, fmt.Errorf("%w: %q", ErrDuplicateDriver, id)
		}
		registered[id] = driver
	}
	return Registry{drivers: registered}, nil
}

func (registry Registry) Lookup(id intent.DriverRef) (Driver, error) {
	driver, exists := registry.drivers[id]
	if !exists {
		return nil, fmt.Errorf("%w: %q", ErrUnknownDriver, id)
	}
	return driver, nil
}
