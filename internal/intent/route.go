package intent

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
)

type routingTable struct {
	device  ResourceID
	context ResourceID
}

func tableFor(device ResourceID, context *ResourceID) routingTable {
	table := routingTable{device: device}
	if context != nil {
		table.context = *context
	}
	return table
}

type connectedInterfaces struct {
	interfaces []CanonicalInterface
	addresses  map[netip.Addr]Name
}

func connectedByTable(interfaces []CanonicalInterface) (map[routingTable]*connectedInterfaces, error) {
	tables := make(map[routingTable]*connectedInterfaces)
	for _, entry := range interfaces {
		if entry.IPv4 == nil {
			continue
		}
		key := tableFor(entry.Target.Device, entry.IPv4.RoutingContext)
		table := tables[key]
		if table == nil {
			table = &connectedInterfaces{addresses: make(map[netip.Addr]Name)}
			tables[key] = table
		}
		for _, prefix := range entry.IPv4.Addresses {
			if other, exists := table.addresses[prefix.Addr()]; exists {
				return nil, fmt.Errorf("device %q: interfaces %q and %q share IPv4 address %s in one routing context", key.device.Name, other, entry.Target.Interface.Name, prefix.Addr())
			}
			table.addresses[prefix.Addr()] = entry.Target.Interface.Name
		}
		table.interfaces = append(table.interfaces, entry)
	}
	return tables, nil
}

func canonicalStaticRoutes(workspace Name, sources []workspaceDocument[StaticRouteSpec], devices map[ResourceID]Device, interfaces []CanonicalInterface, network networkResources) ([]CanonicalStaticRoute, error) {
	tables, err := connectedByTable(interfaces)
	if err != nil {
		return nil, err
	}
	type routeDestination struct {
		table       routingTable
		destination netip.Prefix
	}
	result := make([]CanonicalStaticRoute, 0, len(sources))
	seen := make(map[ResourceID]struct{}, len(sources))
	destinations := make(map[routeDestination]ResourceID, len(sources))
	for _, source := range sources {
		id := documentID(workspace, source.Document)
		if _, exists := seen[id]; exists {
			return nil, fmt.Errorf("duplicate static route %q in scope %q", id.Name, id.Scope)
		}
		route, err := resolveStaticRoute(id, *source.Spec, devices, tables, network)
		if err != nil {
			return nil, fmt.Errorf("static route %q: %w", id.Name, err)
		}
		key := routeDestination{table: tableFor(route.Egress.Device, route.RoutingContext), destination: route.Destination}
		if other, exists := destinations[key]; exists {
			return nil, fmt.Errorf("static routes %q and %q share destination %s in one routing context", other.Name, id.Name, route.Destination)
		}
		seen[id] = struct{}{}
		destinations[key] = id
		result = append(result, route)
	}
	slices.SortFunc(result, func(a, b CanonicalStaticRoute) int { return compareScopeAndName(a.ID, b.ID) })
	return result, nil
}

func resolveStaticRoute(id ResourceID, spec StaticRouteSpec, devices map[ResourceID]Device, tables map[routingTable]*connectedInterfaces, network networkResources) (CanonicalStaticRoute, error) {
	nextHop, alias := spec.NextHop.value, spec.Interface.value
	if spec.Destination.Addr().Is6() || nextHop.Is6() {
		return CanonicalStaticRoute{}, errors.New("IPv6 static routes are unsupported")
	}
	if !spec.Destination.IsValid() || spec.Destination != spec.Destination.Masked() {
		return CanonicalStaticRoute{}, errors.New("destination must be an IPv4 network prefix with host bits cleared")
	}
	if spec.NextHop.set && !unicastIPv4(nextHop) {
		return CanonicalStaticRoute{}, errors.New("nextHop must be a unicast IPv4 address")
	}
	if spec.Interface.set && !namePattern.MatchString(string(alias)) {
		return CanonicalStaticRoute{}, errors.New("interface must be a logical interface alias")
	}
	if !spec.NextHop.set && !spec.Interface.set {
		return CanonicalStaticRoute{}, errors.New("spec needs nextHop, interface, or both")
	}
	device, err := resolveDevice(id.Workspace, spec.Device, devices)
	if err != nil {
		return CanonicalStaticRoute{}, err
	}
	context, err := network.routingContext(spec.RoutingContext, device)
	if err != nil {
		return CanonicalStaticRoute{}, err
	}
	table := tables[tableFor(device, context)]
	if table == nil {
		return CanonicalStaticRoute{}, errors.New("no routed IPv4 interfaces on the device in this routing context")
	}
	egress, err := table.resolveEgress(alias, nextHop)
	if err != nil {
		return CanonicalStaticRoute{}, err
	}
	return CanonicalStaticRoute{ID: id, RoutingContext: context, Destination: spec.Destination, NextHop: nextHop, Egress: egress}, nil
}

func (table *connectedInterfaces) resolveEgress(alias Name, nextHop netip.Addr) (CanonicalEndpoint, error) {
	if _, local := table.addresses[nextHop]; local {
		return CanonicalEndpoint{}, errors.New("nextHop is a local interface address")
	}
	var best CanonicalEndpoint
	bestLength := -1
	ambiguous := false
	usable := false
	for _, entry := range table.interfaces {
		if alias != "" && alias != entry.Target.Interface.Name {
			continue
		}
		if !nextHop.IsValid() {
			return entry.Target, nil
		}
		for _, prefix := range entry.IPv4.Addresses {
			if !prefix.Contains(nextHop) {
				continue
			}
			if prefix.Bits() > bestLength {
				best = entry.Target
				bestLength = prefix.Bits()
				ambiguous = false
				usable = usableIPv4Host(prefix, nextHop)
			} else if prefix.Bits() == bestLength && best != entry.Target {
				ambiguous = true
			}
		}
	}
	if ambiguous {
		return CanonicalEndpoint{}, errors.New("nextHop matches multiple equally specific interfaces. Specify interface explicitly")
	}
	if usable {
		return best, nil
	}
	if !nextHop.IsValid() {
		return CanonicalEndpoint{}, fmt.Errorf("interface %q is not a routed IPv4 interface in this context", alias)
	}
	return CanonicalEndpoint{}, errors.New("nextHop must be a usable host on a directly connected subnet in this routing context")
}
