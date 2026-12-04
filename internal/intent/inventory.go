package intent

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
)

func canonicalSites(workspace Name, sites []Site) ([]CanonicalSite, map[ResourceID]*ResourceID, error) {
	result := make([]CanonicalSite, 0, len(sites))
	parents := make(map[ResourceID]*ResourceID, len(sites))
	for _, site := range sites {
		id := documentID(workspace, site.Document)
		if _, exists := parents[id]; exists {
			return nil, nil, fmt.Errorf("duplicate site %q in scope %q", id.Name, id.Scope)
		}
		entry := CanonicalSite{ID: id}
		if site.Spec.Parent != nil {
			parent, err := site.Spec.Parent.resourceID(workspace, SiteKind)
			if err != nil {
				return nil, nil, fmt.Errorf("site %q: spec.parent: %w", id.Name, err)
			}
			entry.Parent = &parent
		}
		parents[id] = entry.Parent
		result = append(result, entry)
	}
	slices.SortFunc(result, func(a, b CanonicalSite) int { return compareScopeAndName(a.ID, b.ID) })
	if err := validateSiteParents(result, parents); err != nil {
		return nil, nil, err
	}
	return result, parents, nil
}

func validateSiteParents(sites []CanonicalSite, parents map[ResourceID]*ResourceID) error {
	for _, site := range sites {
		if site.Parent != nil {
			if _, exists := parents[*site.Parent]; !exists {
				return fmt.Errorf("site %q: unknown parent site %q in scope %q", site.ID.Name, site.Parent.Name, site.Parent.Scope)
			}
		}
	}
	// Each site has at most one parent. Walking into a site already visited
	// from the same starting point means the parent chain contains a cycle.
	visited := make(map[ResourceID]ResourceID, len(sites))
	for _, site := range sites {
		for node := &site.ID; node != nil; node = parents[*node] {
			if start, seen := visited[*node]; seen {
				if start == site.ID {
					return fmt.Errorf("site parent cycle at %q in scope %q", node.Name, node.Scope)
				}
				break
			}
			visited[*node] = site.ID
		}
	}
	return nil
}

func canonicalDevices(workspace Name, devices []Device, sites map[ResourceID]*ResourceID) ([]CanonicalDevice, map[ResourceID]Device, error) {
	result := make([]CanonicalDevice, 0, len(devices))
	known := make(map[ResourceID]Device, len(devices))
	for _, device := range devices {
		id := documentID(workspace, device.Document)
		if _, exists := known[id]; exists {
			return nil, nil, fmt.Errorf("duplicate device %q in workspace %q, scope %q", id.Name, id.Workspace, id.Scope)
		}
		bindings, err := interfaceBindings(device.Spec.Interfaces)
		if err != nil {
			return nil, nil, fmt.Errorf("device %q: %w", id.Name, err)
		}
		entry := CanonicalDevice{
			ID:                id,
			Driver:            device.Spec.Driver,
			ManagementAddress: device.Spec.Management.Address.Unmap(),
			CredentialRef:     device.Spec.Management.CredentialRef,
			Interfaces:        bindings,
		}
		if device.Spec.Site != nil {
			site, err := device.Spec.Site.resourceID(workspace, SiteKind)
			if err != nil {
				return nil, nil, fmt.Errorf("device %q: spec.site: %w", id.Name, err)
			}
			if _, exists := sites[site]; !exists {
				return nil, nil, fmt.Errorf("device %q: unknown site %q in scope %q", id.Name, site.Name, site.Scope)
			}
			entry.Site = &site
		}
		known[id] = device
		result = append(result, entry)
	}
	slices.SortFunc(result, func(a, b CanonicalDevice) int { return compareScopeAndName(a.ID, b.ID) })
	return result, known, nil
}

var nativeInterfacePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/+-]*$`)

func interfaceBindings(interfaces map[Name]NativeInterface) ([]InterfaceBinding, error) {
	result := make([]InterfaceBinding, 0, len(interfaces))
	used := make(map[NativeInterface]Name, len(interfaces))
	for _, alias := range slices.Sorted(maps.Keys(interfaces)) {
		native := interfaces[alias]
		if !namePattern.MatchString(string(alias)) || !nativeInterfacePattern.MatchString(string(native)) {
			return nil, fmt.Errorf("invalid binding for interface %q", alias)
		}
		if other, exists := used[native]; exists {
			return nil, fmt.Errorf("interfaces %q and %q bind to the same native interface", other, alias)
		}
		used[native] = alias
		result = append(result, InterfaceBinding{Name: alias, Native: native})
	}
	return result, nil
}

func canonicalLinks(workspace Name, links []Link, devices map[ResourceID]Device) ([]CanonicalLink, error) {
	result := make([]CanonicalLink, 0, len(links))
	known := make(map[ResourceID]struct{}, len(links))
	used := make(map[CanonicalEndpoint]ResourceID)
	for _, link := range links {
		id := documentID(workspace, link.Document)
		if _, exists := known[id]; exists {
			return nil, fmt.Errorf("duplicate link %q in scope %q", id.Name, id.Scope)
		}
		if len(link.Spec.Endpoints) != 2 {
			return nil, fmt.Errorf("link %q: expected exactly two endpoints", id.Name)
		}
		entry := CanonicalLink{ID: id}
		for i, reference := range link.Spec.Endpoints {
			endpoint, err := resolveEndpoint(workspace, reference, devices)
			if err != nil {
				return nil, fmt.Errorf("link %q: spec.endpoints[%d]: %w", id.Name, i, err)
			}
			entry.Endpoints[i] = endpoint
		}
		a, b := entry.Endpoints[0], entry.Endpoints[1]
		if a.Device == b.Device {
			return nil, fmt.Errorf("link %q: endpoints must be on different devices", id.Name)
		}
		if compareScopeAndName(a.Device, b.Device) > 0 {
			entry.Endpoints = [2]CanonicalEndpoint{b, a}
		}
		for _, endpoint := range entry.Endpoints {
			if other, exists := used[endpoint]; exists {
				return nil, fmt.Errorf("link %q: device %q interface %q is already used by link %q", id.Name, endpoint.Device.Name, endpoint.Interface.Name, other.Name)
			}
			used[endpoint] = id
		}
		known[id] = struct{}{}
		result = append(result, entry)
	}
	slices.SortFunc(result, func(a, b CanonicalLink) int { return compareScopeAndName(a.ID, b.ID) })
	return result, nil
}

func resolveEndpoint(workspace Name, endpoint LinkEndpoint, devices map[ResourceID]Device) (CanonicalEndpoint, error) {
	id, err := resolveDevice(workspace, endpoint.Device, devices)
	if err != nil {
		return CanonicalEndpoint{}, err
	}
	native, exists := devices[id].Spec.Interfaces[endpoint.Interface]
	if !exists {
		return CanonicalEndpoint{}, fmt.Errorf("unknown interface %q on device %q", endpoint.Interface, id.Name)
	}
	return CanonicalEndpoint{Device: id, Interface: InterfaceBinding{Name: endpoint.Interface, Native: native}}, nil
}

func resolveDevice(workspace Name, reference NamedReference, devices map[ResourceID]Device) (ResourceID, error) {
	id, err := reference.resourceID(workspace, DeviceKind)
	if err != nil {
		return ResourceID{}, err
	}
	if _, exists := devices[id]; !exists {
		return ResourceID{}, fmt.Errorf("unknown device %q in scope %q", id.Name, id.Scope)
	}
	return id, nil
}
