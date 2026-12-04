package intent

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
)

type workspaceDocument[T any] struct {
	Document
	Spec *T `json:"spec"`
}

type SegmentSpec struct {
	L2      SegmentVLAN      `json:"l2"`
	Members []NamedReference `json:"members,omitempty"`
}

type SegmentVLAN struct {
	VLANID uint16 `json:"vlanId"`
}

type RoutingInstanceSpec struct {
	Device NamedReference `json:"device"`
}

type StaticRouteSpec struct {
	Device         NamedReference            `json:"device"`
	RoutingContext *NamedReference           `json:"routingContext,omitempty"`
	Destination    netip.Prefix              `json:"destination"`
	NextHop        optionalValue[netip.Addr] `json:"nextHop,omitzero"`
	Interface      optionalValue[Name]       `json:"interface,omitzero"`
}

type CanonicalSegment struct {
	ID      ResourceID   `json:"id"`
	VLANID  uint16       `json:"vlanId"`
	Members []ResourceID `json:"members,omitempty"`
}

type CanonicalRoutingInstance struct {
	ID     ResourceID `json:"id"`
	Device ResourceID `json:"device"`
}

type CanonicalStaticRoute struct {
	ID             ResourceID        `json:"id"`
	RoutingContext *ResourceID       `json:"routingContext,omitempty"`
	Destination    netip.Prefix      `json:"destination"`
	NextHop        netip.Addr        `json:"nextHop,omitzero"`
	Egress         CanonicalEndpoint `json:"egress"`
}

type networkResources struct {
	segments  map[ResourceID]CanonicalSegment
	instances map[ResourceID]CanonicalRoutingInstance
}

func canonicalSegments(workspace Name, sources []workspaceDocument[SegmentSpec], devices map[ResourceID]Device) ([]CanonicalSegment, map[ResourceID]CanonicalSegment, error) {
	result := make([]CanonicalSegment, 0, len(sources))
	byID := make(map[ResourceID]CanonicalSegment, len(sources))
	type scopedVLAN struct {
		scope Name
		vlan  uint16
	}
	byVLAN := make(map[scopedVLAN]ResourceID, len(sources))
	for _, source := range sources {
		id := documentID(workspace, source.Document)
		if _, exists := byID[id]; exists {
			return nil, nil, fmt.Errorf("duplicate segment %q in scope %q", id.Name, id.Scope)
		}
		vlanID := source.Spec.L2.VLANID
		if vlanID < 1 || vlanID > 4094 {
			return nil, nil, fmt.Errorf("segment %q: spec.l2.vlanId must be between 1 and 4094", id.Name)
		}
		key := scopedVLAN{scope: id.Scope, vlan: vlanID}
		if previous, exists := byVLAN[key]; exists {
			return nil, nil, fmt.Errorf("segments %q and %q share VLAN %d in scope %q", previous.Name, id.Name, vlanID, id.Scope)
		}
		entry := CanonicalSegment{ID: id, VLANID: vlanID}
		seen := make(map[ResourceID]struct{}, len(source.Spec.Members))
		for i, reference := range source.Spec.Members {
			member, err := resolveDevice(workspace, reference, devices)
			if err != nil {
				return nil, nil, fmt.Errorf("segment %q spec.members[%d]: %w", id.Name, i, err)
			}
			if _, exists := seen[member]; exists {
				return nil, nil, fmt.Errorf("segment %q: duplicate member %q in scope %q", id.Name, member.Name, member.Scope)
			}
			seen[member] = struct{}{}
			entry.Members = append(entry.Members, member)
		}
		slices.SortFunc(entry.Members, compareScopeAndName)
		byID[id] = entry
		byVLAN[key] = id
		result = append(result, entry)
	}
	slices.SortFunc(result, func(a, b CanonicalSegment) int { return compareScopeAndName(a.ID, b.ID) })
	return result, byID, nil
}

func canonicalRoutingInstances(workspace Name, sources []workspaceDocument[RoutingInstanceSpec], devices map[ResourceID]Device) ([]CanonicalRoutingInstance, map[ResourceID]CanonicalRoutingInstance, error) {
	result := make([]CanonicalRoutingInstance, 0, len(sources))
	byID := make(map[ResourceID]CanonicalRoutingInstance, len(sources))
	for _, source := range sources {
		id := documentID(workspace, source.Document)
		if _, exists := byID[id]; exists {
			return nil, nil, fmt.Errorf("duplicate routing instance %q in scope %q", id.Name, id.Scope)
		}
		device, err := resolveDevice(workspace, source.Spec.Device, devices)
		if err != nil {
			return nil, nil, fmt.Errorf("routing instance %q spec.device: %w", id.Name, err)
		}
		entry := CanonicalRoutingInstance{ID: id, Device: device}
		byID[id] = entry
		result = append(result, entry)
	}
	slices.SortFunc(result, func(a, b CanonicalRoutingInstance) int { return compareScopeAndName(a.ID, b.ID) })
	return result, byID, nil
}

func (network networkResources) routingContext(reference *NamedReference, device ResourceID) (*ResourceID, error) {
	if reference == nil {
		return nil, nil
	}
	id, err := reference.resourceID(device.Workspace, RoutingInstanceKind)
	if err != nil {
		return nil, err
	}
	instance, exists := network.instances[id]
	if !exists {
		return nil, fmt.Errorf("unknown routing context %q in scope %q", id.Name, id.Scope)
	}
	if instance.Device != device {
		return nil, fmt.Errorf("routing context %q belongs to a different device", id.Name)
	}
	return &id, nil
}

func comparePrefixes(a, b netip.Prefix) int {
	return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
}
