package planner

import (
	"encoding/json"
	"slices"

	"github.com/xmahdi1/netstate/internal/intent"
)

func requestedFields(request DiffRequest) ([]requestField, error) {
	desired := request.Desired
	management := desired.Management
	authoritative := management.Mode == intent.ModeAuthoritative
	prune := authoritative && management.Deletion == intent.DeletionPrune
	if !prune && management.Deletion != intent.DeletionPreserve && management.Deletion != intent.DeletionExplicit {
		return nil, ErrUnsupportedPolicy
	}
	if len(request.Delete) != 0 && management.Deletion != intent.DeletionExplicit {
		return nil, ErrUnsupportedPolicy
	}
	if !validResource(desired.ID, desired.ID.Name, intent.WorkspaceKind) {
		return nil, ErrInvalidScope
	}
	devices := make(map[intent.ResourceID]intent.CanonicalDevice, len(desired.Devices))
	for _, device := range desired.Devices {
		devices[device.ID] = device
	}
	scope := management.Ownership
	if authoritative {
		scope = management.Boundaries
	}
	declared, err := scopeFields(scope, devices, desired.ID.Name)
	if err != nil {
		return nil, err
	}
	deletes, err := scopeFields(request.Delete, devices, desired.ID.Name)
	if err != nil {
		return nil, err
	}
	for field := range deletes {
		if !declared[field] {
			return nil, ErrInvalidScope
		}
	}
	index := indexDesired(desired)
	fields := make([]requestField, 0, len(declared))
	for field := range declared {
		value, valid := index.normalized(field)
		if !valid || deletes[field] && value != nil {
			return nil, ErrInvalidScope
		}
		remove := deletes[field] || prune && value == nil
		if value == nil && !remove && !authoritative {
			continue
		}
		fields = append(fields, requestField{Field: field, desired: value, remove: remove})
	}
	slices.SortFunc(fields, func(a, b requestField) int { return compareField(a.Field, b.Field) })
	return fields, nil
}

func (d desiredIndex) normalized(field Field) (json.RawMessage, bool) {
	value, valid := d.value(field)
	if value == nil || !valid {
		return nil, valid
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	return normalizeValue(field, data)
}

func scopeFields(scope []intent.ManagedResourceFields, inventory map[intent.ResourceID]intent.CanonicalDevice, workspace intent.Name) (map[Field]bool, error) {
	fields := make(map[Field]bool)
	for _, target := range scope {
		device, found := inventory[target.Device]
		if !found || !validResource(target.Device, workspace, intent.DeviceKind) ||
			!validResource(target.Resource, workspace, target.Resource.Kind) || len(target.Fields) == 0 {
			return nil, ErrInvalidScope
		}
		if target.Resource.Kind == intent.InterfaceKind &&
			(target.Resource.Scope != target.Device.Scope || !slices.ContainsFunc(device.Interfaces, func(binding intent.InterfaceBinding) bool {
				return binding.Name == target.Resource.Name
			})) {
			return nil, ErrInvalidScope
		}
		for _, name := range target.Fields {
			field := Field{Device: target.Device, Resource: target.Resource, Name: name}
			if fields[field] || !intent.SupportsManagedField(target.Resource.Kind, name) {
				return nil, ErrInvalidScope
			}
			fields[field] = true
		}
	}
	return fields, nil
}

type interfaceID struct {
	device intent.ResourceID
	name   intent.Name
}

type desiredIndex struct {
	interfaces map[interfaceID]intent.CanonicalInterface
	segments   map[intent.ResourceID]intent.CanonicalSegment
	routes     map[intent.ResourceID]intent.CanonicalStaticRoute
}

func indexDesired(workspace intent.CanonicalWorkspace) desiredIndex {
	index := desiredIndex{
		interfaces: make(map[interfaceID]intent.CanonicalInterface, len(workspace.Interfaces)),
		segments:   make(map[intent.ResourceID]intent.CanonicalSegment, len(workspace.Segments)),
		routes:     make(map[intent.ResourceID]intent.CanonicalStaticRoute, len(workspace.StaticRoutes)),
	}
	for _, link := range workspace.Interfaces {
		index.interfaces[interfaceID{link.Target.Device, link.Target.Interface.Name}] = link
	}
	for _, segment := range workspace.Segments {
		index.segments[segment.ID] = segment
	}
	for _, route := range workspace.StaticRoutes {
		index.routes[route.ID] = route
	}
	return index
}

func (d desiredIndex) value(field Field) (any, bool) {
	switch field.Resource.Kind {
	case intent.InterfaceKind:
		link, found := d.interfaces[interfaceID{field.Device, field.Resource.Name}]
		if found {
			return interfaceValue(link, field.Name), true
		}
	case intent.SegmentKind:
		segment, found := d.segments[field.Resource]
		if found {
			if len(segment.Members) != 0 && !slices.Contains(segment.Members, field.Device) {
				return nil, false
			}
			return segment.VLANID, true
		}
	case intent.StaticRouteKind:
		route, found := d.routes[field.Resource]
		if found {
			if route.Egress.Device != field.Device {
				return nil, false
			}
			return routeValue(route, field.Name), true
		}
	}
	return nil, true
}

func interfaceValue(link intent.CanonicalInterface, field intent.ManagedField) any {
	switch field {
	case "adminState":
		if link.AdminState != "" {
			return link.AdminState
		}
	case "description":
		if link.Description != nil {
			return *link.Description
		}
	case "mtu":
		if link.MTU != 0 {
			return link.MTU
		}
	case "ipv4":
		if link.IPv4 != nil {
			return link.IPv4
		}
	case "switching":
		if link.Switching != nil {
			return link.Switching
		}
	}
	return nil
}

func routeValue(route intent.CanonicalStaticRoute, field intent.ManagedField) any {
	switch field {
	case "destination":
		return route.Destination
	case "nextHop":
		if route.NextHop.IsValid() {
			return route.NextHop
		}
	case "egress":
		return route.Egress
	case "routingContext":
		// A typed nil marshals as the default context, an explicit value.
		return route.RoutingContext
	}
	return nil
}
