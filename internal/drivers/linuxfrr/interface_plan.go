package linuxfrr

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/netip"
	"slices"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var interfaceApply = driver.CapabilityRequest{
	Platform: interfacePlatform, OSRelease: interfaceRelease, Feature: driver.FeatureInterface,
	Transport: interfaceTransport, Operation: driver.OperationApply, Mode: intent.ModeScoped,
}

const (
	setInterfaceAdmin   = "set-interface-admin"
	setInterfaceMTU     = "set-interface-mtu"
	addInterfaceIPv4    = "add-interface-ipv4"
	removeInterfaceIPv4 = "remove-interface-ipv4"
)

type interfaceChange[V comparable] struct {
	Before V `json:"before"`
	After  V `json:"after"`
}

type interfaceAddressChange struct {
	Before  []netip.Prefix `json:"before"`
	Address netip.Prefix   `json:"address"`
}

func planInterface(ctx context.Context, request driver.PlanRequest) ([]driver.NativeOperation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(request.Before) != 1 || len(request.After) != 1 {
		return nil, driver.ErrUnsupportedFeature
	}
	before, after := request.Before[0], request.After[0]
	if request.Resource.Kind != intent.InterfaceKind || before.Resource != request.Resource ||
		after.Resource != request.Resource || before.Field != after.Field ||
		!validInterfaceTransition(request.Change, before, after) {
		return nil, driver.ErrUnsupportedFeature
	}

	switch before.Field {
	case "adminState":
		change, ok := readInterfaceChange(before.Value, after.Value, validAdmin)
		if !ok || request.Change != driver.ChangeUpdate {
			return nil, driver.ErrUnsupportedFeature
		}
		return singleInterfaceOperation(setInterfaceAdmin, request.Resource, change)
	case "mtu":
		change, ok := readInterfaceChange(before.Value, after.Value, validMTU)
		if !ok || request.Change != driver.ChangeUpdate {
			return nil, driver.ErrUnsupportedFeature
		}
		return singleInterfaceOperation(setInterfaceMTU, request.Resource, change)
	case "ipv4":
		initial, ok := interfaceAddresses(before)
		if !ok {
			return nil, driver.ErrUnsupportedFeature
		}
		desired, ok := interfaceAddresses(after)
		if !ok {
			return nil, driver.ErrUnsupportedFeature
		}
		return planInterfaceAddresses(request.Resource, initial, desired)
	default:
		return nil, driver.ErrUnsupportedFeature
	}
}

func validInterfaceTransition(kind driver.ChangeKind, before, after driver.ObservedField) bool {
	switch kind {
	case driver.ChangeCreate:
		return before.State == intent.ObservationAbsent && after.State == intent.ObservationPresent
	case driver.ChangeUpdate:
		return before.State == intent.ObservationPresent && after.State == intent.ObservationPresent
	case driver.ChangeDelete:
		return before.State == intent.ObservationPresent && after.State == intent.ObservationAbsent
	default:
		return false
	}
}

func validAdmin(value intent.AdminState) bool {
	return value == intent.AdminUp || value == intent.AdminDown
}
func validMTU(value uint16) bool { return value >= 68 }

func readInterfaceChange[V comparable](before, after []byte, valid func(V) bool) (interfaceChange[V], bool) {
	var change interfaceChange[V]
	errBefore := jsonv2.Unmarshal(before, &change.Before)
	errAfter := jsonv2.Unmarshal(after, &change.After)
	return change, errBefore == nil && errAfter == nil && valid(change.Before) && valid(change.After) && change.Before != change.After
}

func singleInterfaceOperation(kind string, resource intent.ResourceID, change any) ([]driver.NativeOperation, error) {
	payload, err := json.Marshal(change)
	if err != nil {
		return nil, err
	}
	return []driver.NativeOperation{{Kind: kind, Resource: resource, Payload: payload}}, nil
}

func interfaceAddresses(observed driver.ObservedField) ([]netip.Prefix, bool) {
	if observed.State == intent.ObservationAbsent && len(observed.Value) == 0 {
		return nil, true
	}
	var value intent.CanonicalIPv4
	if observed.State != intent.ObservationPresent ||
		jsonv2.Unmarshal(observed.Value, &value, jsonv2.RejectUnknownMembers(true)) != nil ||
		len(value.Addresses) == 0 || value.RoutingContext != nil || !validInterfaceAddresses(value.Addresses) {
		return nil, false
	}
	sortPrefixes(value.Addresses)
	return value.Addresses, true
}

func validInterfaceAddresses(addresses []netip.Prefix) bool {
	used := make(map[netip.Addr]bool, len(addresses))
	for _, address := range addresses {
		if !validInterfaceAddress(address) || used[address.Addr()] {
			return false
		}
		used[address.Addr()] = true
	}
	return true
}

func validInterfaceAddress(prefix netip.Prefix) bool {
	ip := prefix.Addr()
	return prefix.IsValid() && ip.Is4() && !ip.IsUnspecified() && !ip.IsMulticast() &&
		ip != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

func sortPrefixes(prefixes []netip.Prefix) {
	slices.SortFunc(prefixes, func(a, b netip.Prefix) int {
		return a.Addr().Compare(b.Addr())
	})
}

func planInterfaceAddresses(resource intent.ResourceID, initial, desired []netip.Prefix) ([]driver.NativeOperation, error) {
	var operations []driver.NativeOperation
	current := slices.Clone(initial)
	for _, address := range initial {
		if slices.Contains(desired, address) {
			continue
		}
		if !canRemoveAddress(current, address) {
			return nil, driver.ErrUnsupportedFeature
		}
		operation, err := singleInterfaceOperation(removeInterfaceIPv4, resource, interfaceAddressChange{Before: current, Address: address})
		if err != nil {
			return nil, err
		}
		operations = append(operations, operation...)
		current = slices.DeleteFunc(current, func(prefix netip.Prefix) bool { return prefix == address })
	}
	for _, address := range desired {
		if slices.Contains(current, address) {
			continue
		}
		operation, err := singleInterfaceOperation(addInterfaceIPv4, resource, interfaceAddressChange{Before: current, Address: address})
		if err != nil {
			return nil, err
		}
		operations = append(operations, operation...)
		current = append(current, address)
		sortPrefixes(current)
	}
	return operations, nil
}

// Removing a Linux primary address can also remove secondary addresses on
// that subnet. Keep overlapping addresses outside this removal slice.
func canRemoveAddress(addresses []netip.Prefix, address netip.Prefix) bool {
	return !slices.ContainsFunc(addresses, func(other netip.Prefix) bool {
		return other != address && (address.Contains(other.Addr()) || other.Contains(address.Addr()))
	})
}

func sameInterfaceValue(a, b driver.ObservedField) bool {
	return a.State == b.State && bytes.Equal(a.Value, b.Value)
}
