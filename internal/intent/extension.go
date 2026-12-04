package intent

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

type ExtensionNamespace string

type ExtensionFieldType string

const (
	ExtensionString  ExtensionFieldType = "string"
	ExtensionBoolean ExtensionFieldType = "boolean"
	ExtensionInteger ExtensionFieldType = "integer"
)

type ExtensionFieldSchema struct {
	Type     ExtensionFieldType
	Required bool
}

type ExtensionSchema struct {
	Namespace ExtensionNamespace
	Fields    map[string]ExtensionFieldSchema
}

type VendorExtensionSpec struct {
	Device    NamedReference            `json:"device"`
	Namespace ExtensionNamespace        `json:"namespace"`
	Settings  map[string]jsontext.Value `json:"settings"`
}

type CanonicalExtension struct {
	ID        ResourceID                `json:"id"`
	Device    ResourceID                `json:"device"`
	Namespace ExtensionNamespace        `json:"namespace"`
	Settings  []CanonicalExtensionField `json:"settings"`
}

type CanonicalExtensionField struct {
	Name    string  `json:"name"`
	String  *string `json:"string,omitempty"`
	Boolean *bool   `json:"boolean,omitempty"`
	Integer *int64  `json:"integer,omitempty"`
}

var (
	extensionVersionPattern = regexp.MustCompile(`^v[1-9][0-9]*((alpha|beta)[1-9][0-9]*)?$`)
	extensionFieldPattern   = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)
)

// DriverID validates a namespace and returns its declaring driver.
func (namespace ExtensionNamespace) DriverID() (DriverRef, error) {
	driver, version, found := strings.Cut(string(namespace), "/")
	if !found || !driverPattern.MatchString(driver) || !extensionVersionPattern.MatchString(version) {
		return "", errors.New("extension namespace must contain a driver ID and version")
	}
	return DriverRef(driver), nil
}

func (schema ExtensionSchema) Validate() error {
	if _, err := schema.Namespace.DriverID(); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(schema.Fields)) {
		field := schema.Fields[name]
		if !extensionFieldPattern.MatchString(name) ||
			(field.Type != ExtensionString && field.Type != ExtensionBoolean && field.Type != ExtensionInteger) {
			return fmt.Errorf("extension schema %q: invalid declaration for field %q", schema.Namespace, name)
		}
	}
	return nil
}

func canonicalExtensions(workspace Name, sources []workspaceDocument[VendorExtensionSpec], devices map[ResourceID]Device, schemas []ExtensionSchema) ([]CanonicalExtension, error) {
	registered := make(map[ExtensionNamespace]ExtensionSchema, len(schemas))
	for _, schema := range schemas {
		if err := schema.Validate(); err != nil {
			return nil, err
		}
		if _, exists := registered[schema.Namespace]; exists {
			return nil, fmt.Errorf("duplicate extension schema %q", schema.Namespace)
		}
		registered[schema.Namespace] = schema
	}

	type deviceNamespace struct {
		device    ResourceID
		namespace ExtensionNamespace
	}
	seen := make(map[ResourceID]struct{}, len(sources))
	used := make(map[deviceNamespace]ResourceID, len(sources))
	result := make([]CanonicalExtension, 0, len(sources))
	for _, source := range sources {
		id := documentID(workspace, source.Document)
		if _, exists := seen[id]; exists {
			return nil, fmt.Errorf("duplicate vendor extension %q in scope %q", id.Name, id.Scope)
		}
		extension, err := resolveExtension(id, *source.Spec, devices, registered)
		if err != nil {
			return nil, fmt.Errorf("vendor extension %q: %w", id.Name, err)
		}
		key := deviceNamespace{device: extension.Device, namespace: extension.Namespace}
		if other, exists := used[key]; exists {
			return nil, fmt.Errorf("vendor extensions %q and %q both use namespace %q on device %q", other.Name, id.Name, extension.Namespace, extension.Device.Name)
		}
		seen[id] = struct{}{}
		used[key] = id
		result = append(result, extension)
	}
	slices.SortFunc(result, func(a, b CanonicalExtension) int { return compareScopeAndName(a.ID, b.ID) })
	return result, nil
}

func resolveExtension(id ResourceID, spec VendorExtensionSpec, devices map[ResourceID]Device, schemas map[ExtensionNamespace]ExtensionSchema) (CanonicalExtension, error) {
	device, err := resolveDevice(id.Workspace, spec.Device, devices)
	if err != nil {
		return CanonicalExtension{}, err
	}
	owner, err := spec.Namespace.DriverID()
	if err != nil {
		return CanonicalExtension{}, err
	}
	if devices[device].Spec.Driver != owner {
		return CanonicalExtension{}, fmt.Errorf("namespace %q does not belong to the target device's driver", spec.Namespace)
	}
	schema, exists := schemas[spec.Namespace]
	if !exists {
		return CanonicalExtension{}, fmt.Errorf("unsupported extension namespace %q", spec.Namespace)
	}
	if spec.Settings == nil {
		return CanonicalExtension{}, errors.New("settings must be an object")
	}
	settings := make([]CanonicalExtensionField, 0, len(spec.Settings))
	for _, name := range slices.Sorted(maps.Keys(spec.Settings)) {
		field, exists := schema.Fields[name]
		if !exists {
			return CanonicalExtension{}, fmt.Errorf("unknown extension field %q", name)
		}
		setting, err := decodeExtensionField(name, field.Type, spec.Settings[name])
		if err != nil {
			return CanonicalExtension{}, err
		}
		settings = append(settings, setting)
	}
	for _, name := range slices.Sorted(maps.Keys(schema.Fields)) {
		if _, exists := spec.Settings[name]; schema.Fields[name].Required && !exists {
			return CanonicalExtension{}, fmt.Errorf("missing required extension field %q", name)
		}
	}
	return CanonicalExtension{ID: id, Device: device, Namespace: spec.Namespace, Settings: settings}, nil
}

func decodeExtensionField(name string, fieldType ExtensionFieldType, raw jsontext.Value) (CanonicalExtensionField, error) {
	if bytes.Equal(raw, []byte("null")) {
		return CanonicalExtensionField{}, fmt.Errorf("extension field %q does not allow null", name)
	}
	result := CanonicalExtensionField{Name: name}
	var target any
	switch fieldType {
	case ExtensionString:
		result.String = new(string)
		target = result.String
	case ExtensionBoolean:
		result.Boolean = new(bool)
		target = result.Boolean
	case ExtensionInteger:
		result.Integer = new(int64)
		target = result.Integer
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return CanonicalExtensionField{}, fmt.Errorf("extension field %q must be %s", name, fieldType)
	}
	return result, nil
}
