package intent

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
)

type AdminState string

const (
	AdminUp   AdminState = "up"
	AdminDown AdminState = "down"
)

type InterfaceSettings struct {
	AdminState  optionalString[AdminState] `json:"adminState,omitzero"`
	Description optionalString[string]     `json:"description,omitzero"`
}

type WorkspaceDefaults struct {
	Interfaces InterfaceSettings `json:"interfaces,omitzero"`
}

type InterfaceProfile struct {
	Document
	Spec   *InterfaceProfileSpec `json:"spec"`
	source string
}

type InterfaceProfileSpec struct {
	Extends []NamedReference `json:"extends,omitempty"`
	Targets []ProfileTarget  `json:"targets,omitempty"`
	InterfaceSettings
}

type ProfileTarget struct {
	LinkEndpoint
	InterfaceSettings
}

type CanonicalInterface struct {
	Target      CanonicalEndpoint `json:"target"`
	AdminState  AdminState        `json:"adminState,omitempty"`
	Description *string           `json:"description,omitempty"`
}

type optionalString[T ~string] struct {
	value T
	set   bool
}

func (field optionalString[T]) IsZero() bool {
	return !field.set
}

func (field optionalString[T]) MarshalJSON() ([]byte, error) {
	return json.Marshal(field.value)
}

func (field *optionalString[T]) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || data[0] != '"' {
		return errors.New("expected a string value")
	}
	if err := json.Unmarshal(data, &field.value); err != nil {
		return err
	}
	field.set = true
	return nil
}

type settingAssignment[T ~string] struct {
	value  T
	origin string
}

func (field *settingAssignment[T]) merge(incoming settingAssignment[T], name string) error {
	if incoming.origin == "" {
		return nil
	}
	if field.origin == "" {
		*field = incoming
		return nil
	}
	if field.value != incoming.value {
		return fmt.Errorf("conflicting %s assignments from %s and %s", name, field.origin, incoming.origin)
	}
	return nil
}

type interfaceAssignments struct {
	adminState  settingAssignment[AdminState]
	description settingAssignment[string]
}

func (settings InterfaceSettings) assignments(origin string) (interfaceAssignments, error) {
	var result interfaceAssignments
	if settings.AdminState.set {
		state := settings.AdminState.value
		if state != AdminUp && state != AdminDown {
			return interfaceAssignments{}, fmt.Errorf("%s: adminState must be up or down", origin)
		}
		result.adminState = settingAssignment[AdminState]{value: state, origin: origin}
	}
	if settings.Description.set {
		result.description = settingAssignment[string]{value: settings.Description.value, origin: origin}
	}
	return result, nil
}

func (assignments *interfaceAssignments) merge(incoming interfaceAssignments) error {
	if err := assignments.adminState.merge(incoming.adminState, "adminState"); err != nil {
		return err
	}
	return assignments.description.merge(incoming.description, "description")
}

func (assignments *interfaceAssignments) override(incoming interfaceAssignments) {
	if incoming.adminState.origin != "" {
		assignments.adminState = incoming.adminState
	}
	if incoming.description.origin != "" {
		assignments.description = incoming.description
	}
}

type profileResolver struct {
	workspace Name
	profiles  map[ResourceID]InterfaceProfile
	visiting  map[ResourceID]bool
	resolved  map[ResourceID]interfaceAssignments
}

func (resolver *profileResolver) resolve(id ResourceID) (interfaceAssignments, error) {
	if resolved, exists := resolver.resolved[id]; exists {
		return resolved, nil
	}
	profile := resolver.profiles[id]
	origin := fmt.Sprintf("%s (profile %q)", profile.source, id.Name)
	if resolver.visiting[id] {
		return interfaceAssignments{}, fmt.Errorf("%s: profile inheritance cycle", origin)
	}
	resolver.visiting[id] = true
	var inherited interfaceAssignments
	for _, reference := range profile.Spec.Extends {
		parent, err := reference.resourceID(resolver.workspace, InterfaceProfileKind)
		if err != nil {
			return interfaceAssignments{}, fmt.Errorf("%s: spec.extends: %w", origin, err)
		}
		if _, exists := resolver.profiles[parent]; !exists {
			return interfaceAssignments{}, fmt.Errorf("%s: unknown parent profile %q in scope %q", origin, parent.Name, parent.Scope)
		}
		values, err := resolver.resolve(parent)
		if err != nil {
			return interfaceAssignments{}, err
		}
		if err := inherited.merge(values); err != nil {
			return interfaceAssignments{}, fmt.Errorf("%s: %w", origin, err)
		}
	}
	settings, err := profile.Spec.InterfaceSettings.assignments(origin)
	if err != nil {
		return interfaceAssignments{}, err
	}
	inherited.override(settings)
	delete(resolver.visiting, id)
	resolver.resolved[id] = inherited
	return inherited, nil
}

type targetAssignments struct {
	defaults interfaceAssignments
	explicit interfaceAssignments
}

func composeInterfaces(filename string, workspace Name, defaults InterfaceSettings, profiles []InterfaceProfile, devices map[ResourceID]Device) ([]CanonicalInterface, error) {
	workspaceDefaults, err := defaults.assignments(filename + " (workspace defaults)")
	if err != nil {
		return nil, err
	}
	resolver := profileResolver{
		workspace: workspace,
		profiles:  make(map[ResourceID]InterfaceProfile, len(profiles)),
		visiting:  make(map[ResourceID]bool),
		resolved:  make(map[ResourceID]interfaceAssignments, len(profiles)),
	}
	for _, profile := range profiles {
		id := documentID(workspace, profile.Document)
		if earlier, exists := resolver.profiles[id]; exists {
			return nil, fmt.Errorf("duplicate profile %q in scope %q at %s and %s", id.Name, id.Scope, earlier.source, profile.source)
		}
		resolver.profiles[id] = profile
	}
	byTarget := make(map[CanonicalEndpoint]targetAssignments)
	for _, id := range slices.SortedFunc(maps.Keys(resolver.profiles), compareScopeAndName) {
		values, err := resolver.resolve(id)
		if err != nil {
			return nil, err
		}
		profile := resolver.profiles[id]
		for i, target := range profile.Spec.Targets {
			origin := fmt.Sprintf("%s (profile %q, spec.targets[%d])", profile.source, id.Name, i)
			endpoint, err := resolveEndpoint(workspace, target.LinkEndpoint, devices)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", origin, err)
			}
			explicit, err := target.InterfaceSettings.assignments(origin)
			if err != nil {
				return nil, err
			}
			assignments := byTarget[endpoint]
			if err := assignments.defaults.merge(values); err != nil {
				return nil, fmt.Errorf("device %q interface %q: %w", endpoint.Device.Name, endpoint.Interface.Name, err)
			}
			if err := assignments.explicit.merge(explicit); err != nil {
				return nil, fmt.Errorf("device %q interface %q: %w", endpoint.Device.Name, endpoint.Interface.Name, err)
			}
			byTarget[endpoint] = assignments
		}
	}
	result := make([]CanonicalInterface, 0, len(byTarget))
	for target, values := range byTarget {
		settings := workspaceDefaults
		settings.override(values.defaults)
		settings.override(values.explicit)
		entry := CanonicalInterface{Target: target, AdminState: settings.adminState.value}
		if settings.description.origin != "" {
			entry.Description = &settings.description.value
		}
		result = append(result, entry)
	}
	slices.SortFunc(result, func(a, b CanonicalInterface) int {
		return cmp.Or(compareScopeAndName(a.Target.Device, b.Target.Device), cmp.Compare(a.Target.Interface.Name, b.Target.Interface.Name))
	})
	return result, nil
}
