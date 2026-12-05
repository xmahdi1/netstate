package linuxfrr

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/netip"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

const ipv4Unicast = "frr-routing:ipv4-unicast"

var routeDiscovery = driver.CapabilityRequest{
	Platform: Platform, OSRelease: Release, Transport: "local-frr-vty",
	Feature: driver.FeatureStaticRoute, Operation: driver.OperationDiscover, Mode: intent.ModeScoped,
}

// routeReading is the scoped reply between the local route reader and observer.
// The interface binding, when known, comes from enrolled inventory.
type routeReading struct {
	State   intent.ObservationState  `json:"state"`
	Prefix  netip.Prefix             `json:"prefix"`
	Gateway netip.Addr               `json:"gateway,omitzero"`
	Egress  *intent.InterfaceBinding `json:"egress,omitempty"`
}

func observeStaticRoutes(ctx context.Context, request driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
	observed := driver.Observation{Device: request.Target.Device}
	replies := make(map[intent.ResourceID]routeReading)
	for _, scope := range request.Scope {
		if err := ctx.Err(); err != nil {
			return driver.Observation{}, err
		}
		if scope.Resource.Kind != intent.StaticRouteKind {
			return driver.Observation{}, driver.ErrUnsupportedFeature
		}
		reply, ok := replies[scope.Resource]
		if !ok {
			data, err := reader.ReadResource(scope.Resource)
			if err != nil {
				return driver.Observation{}, err
			}
			if err := jsonv2.Unmarshal(data, &reply); err != nil ||
				!validIPv4Prefix(reply.Prefix) || reply.State > intent.ObservationPresent ||
				reply.State == intent.ObservationPresent && !reply.Gateway.Is4() ||
				reply.Egress != nil && (!reply.Egress.Name.Valid() || !interfaceName.MatchString(string(reply.Egress.Native))) {
				return driver.Observation{}, discovery.ErrInvalidObservation
			}
			replies[scope.Resource] = reply
		}
		for _, name := range scope.Fields {
			value, err := reply.field(request.Target.Device, scope.Resource, name)
			if err != nil {
				return driver.Observation{}, err
			}
			observed.Fields = append(observed.Fields, value)
		}
	}
	return observed, nil
}

func (r routeReading) field(device, resource intent.ResourceID, name intent.ManagedField) (driver.ObservedField, error) {
	result := driver.ObservedField{Resource: resource, Field: name, State: intent.ObservationUnknown}
	var value any
	switch name {
	case "destination":
		value = r.Prefix
	case "nextHop":
		value = r.Gateway
	case "egress":
		if r.State == intent.ObservationPresent && r.Egress == nil {
			return result, nil
		}
		if r.Egress != nil {
			value = intent.CanonicalEndpoint{Device: device, Interface: *r.Egress}
		}
	case "routingContext":
		// A present null value represents the canonical default routing context.
	default:
		return result, nil
	}
	result.State = r.State
	if r.State == intent.ObservationPresent {
		data, err := json.Marshal(value)
		if err != nil {
			return driver.ObservedField{}, discovery.ErrInvalidObservation
		}
		result.Value = data
	}
	return result, nil
}

func validIPv4Prefix(prefix netip.Prefix) bool {
	return prefix.IsValid() && prefix.Addr().Is4() && prefix == prefix.Masked()
}

type frrConfig struct {
	Routing *struct {
		Protocols *struct {
			Entries []struct {
				Type   string `json:"type"`
				Name   string `json:"name"`
				VRF    string `json:"vrf"`
				Static *struct {
					Routes []struct {
						Prefix string         `json:"prefix"`
						Source string         `json:"src-prefix"`
						Family string         `json:"afi-safi"`
						Paths  []frrRoutePath `json:"path-list"`
					} `json:"route-list"`
				} `json:"frr-staticd:staticd"`
			} `json:"control-plane-protocol"`
		} `json:"control-plane-protocols"`
	} `json:"frr-routing:routing"`
}

type frrRoutePath struct {
	Table    *uint32 `json:"table-id"`
	Distance *uint8  `json:"distance"`
	Tag      *uint32 `json:"tag"`
	NextHops struct {
		Entries []frrNextHop `json:"nexthop"`
	} `json:"frr-nexthops"`
	Other map[string]json.RawMessage `json:",embed"`
}

type frrNextHop struct {
	Type      string                     `json:"nh-type"`
	VRF       string                     `json:"vrf"`
	Gateway   string                     `json:"gateway"`
	Interface intent.NativeInterface     `json:"interface"`
	Blackhole string                     `json:"bh-type"`
	OnLink    *bool                      `json:"onlink"`
	Other     map[string]json.RawMessage `json:",embed"`
}

func decodeConfiguredRoute(data []byte, prefix netip.Prefix, bindings map[intent.NativeInterface]intent.InterfaceBinding) (reply routeReading, empty bool, err error) {
	reply.Prefix = prefix
	var object map[string]json.RawMessage
	if err := jsonv2.Unmarshal(data, &object); err != nil || object == nil {
		return reply, false, discovery.ErrInvalidObservation
	}
	if len(object) == 0 {
		return reply, true, nil
	}
	var config frrConfig
	if err := jsonv2.Unmarshal(data, &config); err != nil {
		return reply, false, discovery.ErrInvalidObservation
	}
	if config.Routing == nil || config.Routing.Protocols == nil {
		return reply, false, nil
	}
	protocols := config.Routing.Protocols.Entries
	if len(protocols) != 1 {
		return reply, false, nil
	}
	protocol := protocols[0]
	if protocol.Type != "frr-staticd:staticd" || protocol.Name != "staticd" || protocol.VRF != "default" || protocol.Static == nil {
		return reply, false, nil
	}
	if len(protocol.Static.Routes) != 1 {
		return reply, false, nil
	}
	route := protocol.Static.Routes[0]
	if route.Prefix != "" && route.Prefix != prefix.String() ||
		route.Source != "" && route.Source != "::/0" || route.Family != "" && route.Family != ipv4Unicast {
		return reply, false, discovery.ErrInvalidObservation
	}
	if route.Prefix == "" || route.Source == "" || route.Family == "" || len(route.Paths) != 1 {
		return reply, false, nil
	}
	path := route.Paths[0]
	if path.Table == nil || *path.Table != 0 || path.Distance == nil || *path.Distance != 1 ||
		path.Tag == nil || *path.Tag != 0 || len(path.Other) != 0 || len(path.NextHops.Entries) != 1 {
		return reply, false, nil
	}
	hop := path.NextHops.Entries[0]
	if hop.Type != "ip4-ifindex" || hop.VRF != "default" || hop.OnLink == nil || *hop.OnLink ||
		hop.Gateway == "" || hop.Interface == "" || hop.Blackhole != "null" || len(hop.Other) != 0 {
		return reply, false, nil
	}
	gateway, err := netip.ParseAddr(hop.Gateway)
	if err != nil || !gateway.Is4() || !interfaceName.MatchString(string(hop.Interface)) {
		return reply, false, discovery.ErrInvalidObservation
	}
	reply.State, reply.Gateway = intent.ObservationPresent, gateway
	if binding, ok := bindings[hop.Interface]; ok {
		reply.Egress = &binding
	}
	return reply, false, nil
}

func routeInRIB(data []byte, prefix netip.Prefix, status byte) (intent.ObservationState, error) {
	var object map[string]json.RawMessage
	if err := jsonv2.Unmarshal(data, &object); err != nil || object == nil {
		return intent.ObservationUnknown, discovery.ErrInvalidObservation
	}
	if len(object) == 0 && status == 1 {
		// Zebra returns CMD_WARNING with an empty object for a missing exact route.
		return intent.ObservationAbsent, nil
	}
	for key := range object {
		if key != prefix.String() {
			return intent.ObservationUnknown, discovery.ErrInvalidObservation
		}
	}
	if status != 0 {
		return intent.ObservationUnknown, discovery.ErrReadFailed
	}
	// A RIB-only route does not establish a configured static route.
	return intent.ObservationUnknown, nil
}
