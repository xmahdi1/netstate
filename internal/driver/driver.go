// Package driver defines the offline driver contract and registry.
package driver

import (
	"context"
	"fmt"
	"maps"

	"github.com/xmahdi1/netstate/internal/intent"
)

type Feature string

type Capabilities struct {
	Render  []Feature
	Entries []Capability
}

type Driver interface {
	ID() intent.DriverRef
	Capabilities() Capabilities
	Render(ctx context.Context, device intent.Name, feature Feature) (string, error)
}

type ExtensionProvider interface {
	ExtensionSchemas() []intent.ExtensionSchema
}

type ErrorCode string

const (
	ErrUnsupportedFeature     ErrorCode = "unsupported_feature"
	ErrUnknownState           ErrorCode = "unknown_state"
	ErrDuplicateDriver        ErrorCode = "duplicate_driver"
	ErrInvalidDriver          ErrorCode = "invalid_driver"
	ErrUnknownDriver          ErrorCode = "unknown_driver"
	ErrUnverifiedCapability   ErrorCode = "unverified_capability"
	ErrAmbiguousCapability    ErrorCode = "ambiguous_capability"
	ErrInvalidExtensionSchema ErrorCode = "invalid_extension_schema"
)

func (code ErrorCode) Error() string {
	return string(code)
}

// Registry holds the drivers supplied at construction time.
type Registry struct {
	drivers map[intent.DriverRef]Driver
	schemas []intent.ExtensionSchema
}

func NewRegistry(drivers ...Driver) (Registry, error) {
	registered := make(map[intent.DriverRef]Driver, len(drivers))
	var schemas []intent.ExtensionSchema
	namespaces := make(map[intent.ExtensionNamespace]struct{})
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
		if provider, ok := driver.(ExtensionProvider); ok {
			for _, schema := range provider.ExtensionSchemas() {
				if err := schema.Validate(); err != nil {
					return Registry{}, fmt.Errorf("%w: %w", ErrInvalidExtensionSchema, err)
				}
				owner, err := schema.Namespace.DriverID()
				if err != nil || owner != id {
					return Registry{}, fmt.Errorf("%w: namespace %q does not belong to driver %q", ErrInvalidExtensionSchema, schema.Namespace, id)
				}
				if _, exists := namespaces[schema.Namespace]; exists {
					return Registry{}, fmt.Errorf("%w: duplicate namespace %q", ErrInvalidExtensionSchema, schema.Namespace)
				}
				namespaces[schema.Namespace] = struct{}{}
				schema.Fields = maps.Clone(schema.Fields)
				schemas = append(schemas, schema)
			}
		}
		registered[id] = driver
	}
	return Registry{drivers: registered, schemas: schemas}, nil
}

func (registry Registry) ExtensionSchemas() []intent.ExtensionSchema {
	schemas := make([]intent.ExtensionSchema, 0, len(registry.schemas))
	for _, schema := range registry.schemas {
		schema.Fields = maps.Clone(schema.Fields)
		schemas = append(schemas, schema)
	}
	return schemas
}

func (registry Registry) Lookup(id intent.DriverRef) (Driver, error) {
	driver, exists := registry.drivers[id]
	if !exists {
		return nil, fmt.Errorf("%w: %q", ErrUnknownDriver, id)
	}
	return driver, nil
}
