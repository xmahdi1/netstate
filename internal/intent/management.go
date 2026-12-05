package intent

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
)

type ManagementMode string

const (
	ModeScoped        ManagementMode = "scoped"
	ModeAuthoritative ManagementMode = "authoritative"
)

type DeletionPolicy string

const (
	DeletionPreserve DeletionPolicy = "preserve"
	DeletionExplicit DeletionPolicy = "explicit"
	DeletionPrune    DeletionPolicy = "prune"
)

type ManagedField string

type ManagementTarget struct {
	Device   NamedReference `json:"device"`
	Resource ResourceRef    `json:"resource"`
	Fields   []ManagedField `json:"fields"`
}

type WorkspaceManagementSpec struct {
	Mode       optionalValue[ManagementMode] `json:"mode,omitzero"`
	Deletion   optionalValue[DeletionPolicy] `json:"deletion,omitzero"`
	Ownership  []ManagementTarget            `json:"ownership,omitempty"`
	Adopt      []ManagementTarget            `json:"adopt,omitempty"`
	Boundaries []ManagementTarget            `json:"boundaries,omitempty"`
}

type ManagedResourceFields struct {
	Device   ResourceID     `json:"device"`
	Resource ResourceID     `json:"resource"`
	Fields   []ManagedField `json:"fields"`
}

// CanonicalManagement records intent for future planning. It carries no observed
// state, ownership proof, approval, or executable removals.
type CanonicalManagement struct {
	Mode       ManagementMode          `json:"mode"`
	Deletion   DeletionPolicy          `json:"deletion"`
	Ownership  []ManagedResourceFields `json:"ownership,omitempty"`
	Adopt      []ManagedResourceFields `json:"adopt,omitempty"`
	Boundaries []ManagedResourceFields `json:"boundaries,omitempty"`
}

func canonicalManagement(workspace Name, spec WorkspaceManagementSpec, devices map[ResourceID]Device, segments map[ResourceID]CanonicalSegment, routes []CanonicalStaticRoute) (CanonicalManagement, error) {
	result := CanonicalManagement{Mode: ModeScoped, Deletion: DeletionPreserve}
	if spec.Mode.set {
		result.Mode = spec.Mode.value
	}
	if spec.Deletion.set {
		result.Deletion = spec.Deletion.value
	}
	switch result.Mode {
	case ModeScoped:
		if len(spec.Boundaries) != 0 {
			return CanonicalManagement{}, errors.New("boundaries require authoritative mode")
		}
	case ModeAuthoritative:
		if len(spec.Boundaries) == 0 {
			return CanonicalManagement{}, errors.New("authoritative mode requires at least one explicit boundary")
		}
	default:
		return CanonicalManagement{}, errors.New("mode must be scoped or authoritative")
	}
	switch result.Deletion {
	case DeletionPreserve, DeletionExplicit, DeletionPrune:
	default:
		return CanonicalManagement{}, errors.New("deletion must be preserve, explicit, or prune")
	}

	restrictedDevices := make(map[ResourceID][]ResourceID)
	for id, segment := range segments {
		if len(segment.Members) != 0 {
			restrictedDevices[id] = segment.Members
		}
	}
	for _, route := range routes {
		restrictedDevices[route.ID] = []ResourceID{route.Egress.Device}
	}
	seen := make(map[managedFieldKey]string)
	for _, group := range []struct {
		name   string
		input  []ManagementTarget
		output *[]ManagedResourceFields
	}{
		{"ownership", spec.Ownership, &result.Ownership},
		{"adopt", spec.Adopt, &result.Adopt},
		{"boundaries", spec.Boundaries, &result.Boundaries},
	} {
		for i, target := range group.input {
			location := fmt.Sprintf("%s[%d]", group.name, i)
			entry, err := resolveManagedFields(workspace, target, devices, restrictedDevices)
			if err != nil {
				return CanonicalManagement{}, fmt.Errorf("%s: %w", location, err)
			}
			for _, field := range entry.Fields {
				key := managedFieldKey{device: entry.Device, resource: entry.Resource, field: field}
				if previous, exists := seen[key]; exists {
					return CanonicalManagement{}, fmt.Errorf("%s overlaps %s on device %q, %s %q, field %q", location, previous, key.device.Name, key.resource.Kind, key.resource.Name, key.field)
				}
				seen[key] = location
			}
			*group.output = append(*group.output, entry)
		}
		slices.SortFunc(*group.output, compareManagedFields)
	}
	return result, nil
}

type managedFieldKey struct {
	device   ResourceID
	resource ResourceID
	field    ManagedField
}

func resolveManagedFields(workspace Name, target ManagementTarget, devices map[ResourceID]Device, restrictedDevices map[ResourceID][]ResourceID) (ManagedResourceFields, error) {
	device, err := resolveDevice(workspace, target.Device, devices)
	if err != nil {
		return ManagedResourceFields{}, err
	}
	switch target.Resource.Kind {
	case InterfaceKind:
		if target.Resource.Scope != "" {
			return ManagedResourceFields{}, errors.New("omit resource.scope for interfaces. The device supplies the scope")
		}
		if _, exists := devices[device].Spec.Interfaces[target.Resource.Name]; !exists {
			return ManagedResourceFields{}, fmt.Errorf("unknown interface %q on device %q", target.Resource.Name, device.Name)
		}
		target.Resource.Scope = device.Scope
	case SegmentKind, StaticRouteKind:
	default:
		return ManagedResourceFields{}, fmt.Errorf("unsupported managed resource kind %q", target.Resource.Kind)
	}
	reference := NamedReference{Name: target.Resource.Name, Scope: target.Resource.Scope}
	resource, err := reference.resourceID(workspace, target.Resource.Kind)
	if err != nil {
		return ManagedResourceFields{}, err
	}
	if allowed, restricted := restrictedDevices[resource]; restricted && !slices.Contains(allowed, device) {
		return ManagedResourceFields{}, fmt.Errorf("%s %q does not target device %q", resource.Kind, resource.Name, device.Name)
	}
	if len(target.Fields) == 0 {
		return ManagedResourceFields{}, errors.New("fields must name at least one managed field")
	}
	fields := slices.Clone(target.Fields)
	slices.Sort(fields)
	for i, field := range fields {
		if !SupportsManagedField(target.Resource.Kind, field) {
			return ManagedResourceFields{}, fmt.Errorf("unsupported managed field %q for %s", field, resource.Kind)
		}
		if i > 0 && fields[i-1] == field {
			return ManagedResourceFields{}, fmt.Errorf("duplicate managed field %q", field)
		}
	}
	return ManagedResourceFields{Device: device, Resource: resource, Fields: fields}, nil
}

// SupportsManagedField reports whether the canonical model manages a field.
func SupportsManagedField(kind Kind, field ManagedField) bool {
	switch kind {
	case InterfaceKind:
		return slices.Contains([]ManagedField{"adminState", "description", "ipv4", "mtu", "switching"}, field)
	case SegmentKind:
		return field == "vlanId"
	case StaticRouteKind:
		return slices.Contains([]ManagedField{"destination", "nextHop", "egress", "routingContext"}, field)
	default:
		return false
	}
}

func compareManagedFields(a, b ManagedResourceFields) int {
	return cmp.Or(compareScopeAndName(a.Device, b.Device), cmp.Compare(a.Resource.Kind, b.Resource.Kind),
		compareScopeAndName(a.Resource, b.Resource), slices.Compare(a.Fields, b.Fields))
}
