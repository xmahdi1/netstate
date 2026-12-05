package srlinux

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/netip"
	"slices"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var interfaceDiscovery = driver.CapabilityRequest{
	Platform: Platform, OSRelease: Release, Transport: "gnmi-tls",
	Feature: driver.FeatureInterface, Operation: driver.OperationDiscover, Mode: intent.ModeScoped,
}

type interfaceReading struct {
	Admin *string         `json:"adminState,omitempty"`
	IPv4  json.RawMessage `json:"ipv4,omitempty"`
}

func (Driver) Observe(ctx context.Context, request driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
	if err := ctx.Err(); err != nil {
		return driver.Observation{}, err
	}
	if reader == nil {
		return driver.Observation{}, discovery.ErrReadFailed
	}
	switch request.Target.Capability {
	case interfaceDiscovery:
		return observeInterfaces(ctx, request, reader)
	case routeDiscovery:
		return observeRoutes(ctx, request, reader)
	default:
		return driver.Observation{}, driver.ErrUnsupportedFeature
	}
}

func observeInterfaces(ctx context.Context, request driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
	result := driver.Observation{Device: request.Target.Device}
	replies := make(map[intent.ResourceID]interfaceReading)
	for _, scope := range request.Scope {
		if scope.Resource.Kind != intent.InterfaceKind {
			return driver.Observation{}, driver.ErrUnsupportedFeature
		}
		for _, field := range scope.Fields {
			if err := ctx.Err(); err != nil {
				return driver.Observation{}, err
			}
			if field != "adminState" && field != "ipv4" {
				continue
			}
			reply, ready := replies[scope.Resource]
			if !ready {
				native, err := reader.ReadResource(scope.Resource)
				if err != nil {
					return driver.Observation{}, err
				}
				if err := jsonv2.Unmarshal(native, &reply); err != nil {
					return driver.Observation{}, discovery.ErrInvalidObservation
				}
				replies[scope.Resource] = reply
			}
			observed, err := reply.field(scope.Resource, field)
			if err != nil {
				return driver.Observation{}, err
			}
			result.Fields = append(result.Fields, observed)
		}
	}
	return result, nil
}

func (r interfaceReading) field(id intent.ResourceID, field intent.ManagedField) (driver.ObservedField, error) {
	result := driver.ObservedField{Resource: id, Field: field, State: intent.ObservationUnknown}
	var value any
	switch field {
	case "adminState":
		if r.Admin == nil {
			return result, nil
		}
		switch *r.Admin {
		case "enable":
			value = intent.AdminUp
		case "disable":
			value = intent.AdminDown
		default:
			return result, nil
		}
	case "ipv4":
		addresses, err := decodeIPv4(r.IPv4)
		if err != nil || addresses == nil {
			return result, err
		}
		if len(addresses) == 0 {
			result.State = intent.ObservationAbsent
			return result, nil
		}
		value = intent.CanonicalIPv4{Addresses: addresses}
	}
	data, err := json.Marshal(value)
	if err != nil {
		return result, discovery.ErrInvalidObservation
	}
	result.State, result.Value = intent.ObservationPresent, data
	return result, nil
}

func decodeIPv4(data json.RawMessage) ([]netip.Prefix, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var reply struct {
		Admin   string          `json:"admin-state"`
		DHCP    json.RawMessage `json:"dhcp-client"`
		Address []struct {
			Prefix string                     `json:"ip-prefix"`
			Other  map[string]json.RawMessage `json:",embed"`
		} `json:"address"`
	}
	if err := jsonv2.Unmarshal(data, &reply); err != nil {
		return nil, discovery.ErrInvalidObservation
	}
	if reply.Admin != "enable" || reply.DHCP != nil || reply.Address == nil {
		return nil, nil
	}
	addresses := make([]netip.Prefix, 0, len(reply.Address))
	seen := make(map[netip.Addr]bool, len(reply.Address))
	for _, entry := range reply.Address {
		if entry.Prefix == "" || len(entry.Other) != 0 {
			return nil, nil
		}
		prefix, err := netip.ParsePrefix(entry.Prefix)
		if err != nil || !prefix.Addr().Is4() || seen[prefix.Addr()] {
			return nil, discovery.ErrInvalidObservation
		}
		seen[prefix.Addr()] = true
		addresses = append(addresses, prefix)
	}
	slices.SortFunc(addresses, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	})
	return addresses, nil
}
