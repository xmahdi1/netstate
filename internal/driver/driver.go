// Package driver defines the first-party driver contracts and registry.
package driver

import (
	"fmt"
	"maps"
	"slices"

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
	ErrIncompleteDriver       ErrorCode = "incomplete_driver"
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
		if err := validateCapabilities(driver); err != nil {
			return Registry{}, fmt.Errorf("driver %q: %w", id, err)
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

// validateCapabilities rejects declared operations without an implementation.
func validateCapabilities(driver Driver) error {
	seen := make(map[CapabilityRequest]struct{})
	for _, entry := range driver.Capabilities().Entries {
		if err := entry.CapabilityRequest.validate(); err != nil {
			return err
		}
		if _, exists := seen[entry.CapabilityRequest]; exists {
			return fmt.Errorf("%w: more than one declaration for %q", ErrAmbiguousCapability, entry.Feature)
		}
		seen[entry.CapabilityRequest] = struct{}{}
		if err := entry.validateEvidence(); err != nil {
			return err
		}
		var implemented bool
		switch entry.Operation {
		case OperationRender:
			_, implemented = driver.(Renderer)
		case OperationDiscover:
			_, implemented = driver.(Observer)
		case OperationPlan:
			_, implemented = driver.(Planner)
		case OperationApply:
			_, implemented = driver.(Executor)
		case OperationVerify:
			_, implemented = driver.(Verifier)
		case OperationRecover:
			_, implemented = driver.(Recoverer)
		}
		if !implemented {
			return fmt.Errorf("%w: declared %s for %q", ErrIncompleteDriver, entry.Operation, entry.Feature)
		}
	}
	return nil
}

func (registry Registry) ExtensionSchemas() []intent.ExtensionSchema {
	schemas := make([]intent.ExtensionSchema, 0, len(registry.schemas))
	for _, schema := range registry.schemas {
		schema.Fields = maps.Clone(schema.Fields)
		schemas = append(schemas, schema)
	}
	return schemas
}

func (registry Registry) IDs() []intent.DriverRef {
	return slices.Sorted(maps.Keys(registry.drivers))
}

func (registry Registry) Lookup(id intent.DriverRef) (Driver, error) {
	driver, exists := registry.drivers[id]
	if !exists {
		return nil, fmt.Errorf("%w: %q", ErrUnknownDriver, id)
	}
	return driver, nil
}
