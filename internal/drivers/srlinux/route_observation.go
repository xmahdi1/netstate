package srlinux

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/netip"
	"regexp"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var routeDiscovery = driver.CapabilityRequest{
	Platform: Platform, OSRelease: Release, Transport: interfaceDiscovery.Transport,
	Feature: driver.FeatureStaticRoute, Operation: driver.OperationDiscover, Mode: intent.ModeScoped,
}

type routeReading struct {
	Prefix  netip.Prefix            `json:"prefix"`
	Gateway netip.Addr              `json:"gateway,omitzero"`
	State   intent.ObservationState `json:"state"`
}

func observeRoutes(ctx context.Context, request driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
	result := driver.Observation{Device: request.Target.Device}
	replies := make(map[intent.ResourceID]routeReading)
	for _, scope := range request.Scope {
		if err := ctx.Err(); err != nil {
			return driver.Observation{}, err
		}
		if scope.Resource.Kind != intent.StaticRouteKind {
			return driver.Observation{}, driver.ErrUnsupportedFeature
		}
		reply, ready := replies[scope.Resource]
		if !ready {
			native, err := reader.ReadResource(scope.Resource)
			if err != nil {
				return driver.Observation{}, err
			}
			if err := jsonv2.Unmarshal(native, &reply); err != nil ||
				!validRoutePrefix(reply.Prefix) || reply.State > intent.ObservationPresent ||
				reply.Gateway.IsValid() && (!reply.Gateway.Is4() || reply.State != intent.ObservationPresent) {
				return driver.Observation{}, discovery.ErrInvalidObservation
			}
			replies[scope.Resource] = reply
		}
		for _, field := range scope.Fields {
			observed, err := reply.field(scope.Resource, field)
			if err != nil {
				return driver.Observation{}, err
			}
			result.Fields = append(result.Fields, observed)
		}
	}
	return result, nil
}

func (r routeReading) field(id intent.ResourceID, field intent.ManagedField) (driver.ObservedField, error) {
	result := driver.ObservedField{Resource: id, Field: field, State: intent.ObservationUnknown}
	var value any
	switch field {
	case "destination":
		value = r.Prefix
	case "nextHop":
		if r.State == intent.ObservationPresent && !r.Gateway.IsValid() {
			return result, nil
		}
		value = r.Gateway
	case "routingContext":
		// A present null value identifies the canonical default network instance.
	case "egress":
		if r.State == intent.ObservationPresent {
			return result, nil
		}
	default:
		return result, nil
	}
	result.State = r.State
	if r.State == intent.ObservationPresent {
		value, err := json.Marshal(value)
		if err != nil {
			return driver.ObservedField{}, discovery.ErrInvalidObservation
		}
		result.Value = value
	}
	return result, nil
}

func validRoutePrefix(prefix netip.Prefix) bool {
	return prefix.IsValid() && prefix.Addr().Is4() && prefix == prefix.Masked()
}

var nextHopGroupName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

func decodeStaticRoute(data json.RawMessage, prefix netip.Prefix) (routeReading, string, error) {
	observation := routeReading{Prefix: prefix}
	var route *struct {
		Prefix     string                     `json:"prefix"`
		AdminState string                     `json:"admin-state"`
		Group      string                     `json:"next-hop-group"`
		Preference *uint8                     `json:"preference"`
		Metric     *uint32                    `json:"metric"`
		Other      map[string]json.RawMessage `json:",embed"`
	}
	if err := jsonv2.Unmarshal(data, &route); err != nil {
		return observation, "", discovery.ErrInvalidObservation
	}
	if route == nil {
		return observation, "", nil
	}
	if route.Prefix != "" && route.Prefix != prefix.String() {
		return observation, "", discovery.ErrInvalidObservation
	}
	if route.AdminState == "" && route.Group == "" && route.Preference == nil && route.Metric == nil && len(route.Other) == 0 {
		return observation, "", nil
	}
	observation.State = intent.ObservationPresent
	if route.AdminState != "enable" || !nextHopGroupName.MatchString(route.Group) || len(route.Other) != 0 ||
		route.Preference != nil && *route.Preference != 5 || route.Metric != nil && *route.Metric != 1 {
		return observation, "", nil
	}
	return observation, route.Group, nil
}

func decodeNextHop(data json.RawMessage, name string) (netip.Addr, error) {
	var group *struct {
		Name       string `json:"name"`
		AdminState string `json:"admin-state"`
		NextHops   []struct {
			Index      *uint16                    `json:"index"`
			AdminState string                     `json:"admin-state"`
			Address    string                     `json:"ip-address"`
			Resolve    *bool                      `json:"resolve"`
			Other      map[string]json.RawMessage `json:",embed"`
		} `json:"nexthop"`
		Other map[string]json.RawMessage `json:",embed"`
	}
	if err := jsonv2.Unmarshal(data, &group); err != nil {
		return netip.Addr{}, discovery.ErrInvalidObservation
	}
	if group == nil {
		return netip.Addr{}, nil
	}
	if group.Name != "" && group.Name != name {
		return netip.Addr{}, discovery.ErrInvalidObservation
	}
	if group.AdminState != "enable" || len(group.NextHops) != 1 || len(group.Other) != 0 {
		return netip.Addr{}, nil
	}
	hop := group.NextHops[0]
	if hop.Index == nil || hop.Address == "" || hop.Resolve == nil || *hop.Resolve ||
		(hop.AdminState != "" && hop.AdminState != "enable") || len(hop.Other) != 0 {
		return netip.Addr{}, nil
	}
	address, err := netip.ParseAddr(hop.Address)
	if err != nil {
		return netip.Addr{}, discovery.ErrInvalidObservation
	}
	if !address.Is4() || address.IsUnspecified() || address.IsMulticast() {
		return netip.Addr{}, nil
	}
	return address, nil
}
