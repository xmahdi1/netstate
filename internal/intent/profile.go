package intent

import (
	"bytes"
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

type AdminState string

const (
	AdminUp   AdminState = "up"
	AdminDown AdminState = "down"
)

type InterfaceSettings struct {
	AdminState  optionalValue[AdminState]    `json:"adminState,omitzero"`
	Description optionalValue[string]        `json:"description,omitzero"`
	MTU         optionalValue[uint16]        `json:"mtu,omitzero"`
	Switching   optionalValue[SwitchingSpec] `json:"switching,omitzero"`
	IPv4        optionalValue[IPv4Spec]      `json:"ipv4,omitzero"`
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
	Target      CanonicalEndpoint   `json:"target"`
	AdminState  AdminState          `json:"adminState,omitempty"`
	Description *string             `json:"description,omitempty"`
	MTU         uint16              `json:"mtu,omitempty"`
	Switching   *CanonicalSwitching `json:"switching,omitempty"`
	IPv4        *CanonicalIPv4      `json:"ipv4,omitempty"`
}

type optionalValue[T any] struct {
	value T
	set   bool
}

func (field optionalValue[T]) IsZero() bool {
	return !field.set
}

func (field optionalValue[T]) MarshalJSON() ([]byte, error) {
	return json.Marshal(field.value)
}

func (field *optionalValue[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		return errors.New("explicit null is not supported")
	}
	if err := json.Unmarshal(data, &field.value, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	field.set = true
	return nil
}

type settingAssignment[T any] struct {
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
	if !reflect.DeepEqual(field.value, incoming.value) {
		return fmt.Errorf("conflicting %s assignments from %s and %s", name, field.origin, incoming.origin)
	}
	return nil
}

type interfaceAssignments struct {
	adminState  settingAssignment[AdminState]
	description settingAssignment[string]
	mtu         settingAssignment[uint16]
	switching   settingAssignment[SwitchingSpec]
	ipv4        settingAssignment[IPv4Spec]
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
	if settings.MTU.set {
		if settings.MTU.value < 68 {
			return interfaceAssignments{}, fmt.Errorf("%s: mtu must be between 68 and 65535", origin)
		}
		result.mtu = settingAssignment[uint16]{value: settings.MTU.value, origin: origin}
	}
	if settings.Switching.set {
		value, err := normalizeSwitching(settings.Switching.value)
		if err != nil {
			return interfaceAssignments{}, fmt.Errorf("%s: %w", origin, err)
		}
		result.switching = settingAssignment[SwitchingSpec]{value: value, origin: origin}
	}
	if settings.IPv4.set {
		value, err := normalizeIPv4(settings.IPv4.value)
		if err != nil {
			return interfaceAssignments{}, fmt.Errorf("%s: %w", origin, err)
		}
		result.ipv4 = settingAssignment[IPv4Spec]{value: value, origin: origin}
	}
	return result, nil
}

func (assignments *interfaceAssignments) merge(incoming interfaceAssignments) error {
	if err := assignments.adminState.merge(incoming.adminState, "adminState"); err != nil {
		return err
	}
	if err := assignments.description.merge(incoming.description, "description"); err != nil {
		return err
	}
	if err := assignments.mtu.merge(incoming.mtu, "mtu"); err != nil {
		return err
	}
	if err := assignments.switching.merge(incoming.switching, "switching"); err != nil {
		return err
	}
	return assignments.ipv4.merge(incoming.ipv4, "ipv4")
}

func (assignments *interfaceAssignments) override(incoming interfaceAssignments) {
	if incoming.adminState.origin != "" {
		assignments.adminState = incoming.adminState
	}
	if incoming.description.origin != "" {
		assignments.description = incoming.description
	}
	if incoming.mtu.origin != "" {
		assignments.mtu = incoming.mtu
	}
	if incoming.switching.origin != "" {
		assignments.switching = incoming.switching
	}
	if incoming.ipv4.origin != "" {
		assignments.ipv4 = incoming.ipv4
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

func composeInterfaces(filename string, workspace Name, defaults InterfaceSettings, profiles []InterfaceProfile, devices map[ResourceID]Device, network networkResources) ([]CanonicalInterface, error) {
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
	for _, target := range slices.SortedFunc(maps.Keys(byTarget), compareEndpoints) {
		values := byTarget[target]
		settings := workspaceDefaults
		settings.override(values.defaults)
		settings.override(values.explicit)
		entry := CanonicalInterface{Target: target, AdminState: settings.adminState.value, MTU: settings.mtu.value}
		if settings.description.origin != "" {
			entry.Description = &settings.description.value
		}
		if err := network.resolveInterfaceSettings(&entry, settings); err != nil {
			return nil, fmt.Errorf("device %q interface %q: %w", target.Device.Name, target.Interface.Name, err)
		}
		result = append(result, entry)
	}
	return result, nil
}

func compareEndpoints(a, b CanonicalEndpoint) int {
	return cmp.Or(compareScopeAndName(a.Device, b.Device), cmp.Compare(a.Interface.Name, b.Interface.Name))
}
