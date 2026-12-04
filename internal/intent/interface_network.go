package intent

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
)

type SwitchingMode string

const (
	SwitchAccess SwitchingMode = "access"
	SwitchTrunk  SwitchingMode = "trunk"
)

type SwitchingSpec struct {
	Mode            SwitchingMode    `json:"mode"`
	AccessSegment   *NamedReference  `json:"accessSegment,omitempty"`
	AllowedSegments []NamedReference `json:"allowedSegments,omitempty"`
	NativeSegment   *NamedReference  `json:"nativeSegment,omitempty"`
	TaggedOnly      bool             `json:"taggedOnly,omitempty"`
}

type IPv4Spec struct {
	Addresses      []netip.Prefix  `json:"addresses"`
	RoutingContext *NamedReference `json:"routingContext,omitempty"`
}

type CanonicalSwitching struct {
	Mode            SwitchingMode `json:"mode"`
	AccessSegment   *ResourceID   `json:"accessSegment,omitempty"`
	AllowedSegments []ResourceID  `json:"allowedSegments,omitempty"`
	NativeSegment   *ResourceID   `json:"nativeSegment,omitempty"`
	TaggedOnly      bool          `json:"taggedOnly,omitempty"`
}

type CanonicalIPv4 struct {
	Addresses      []netip.Prefix `json:"addresses"`
	RoutingContext *ResourceID    `json:"routingContext,omitempty"`
}

func normalizeSwitching(spec SwitchingSpec) (SwitchingSpec, error) {
	switch spec.Mode {
	case SwitchAccess:
		if spec.AccessSegment == nil || len(spec.AllowedSegments) != 0 || spec.NativeSegment != nil || spec.TaggedOnly {
			return SwitchingSpec{}, errors.New("switching access mode requires only accessSegment")
		}
		spec.AllowedSegments = nil
	case SwitchTrunk:
		if spec.AccessSegment != nil || len(spec.AllowedSegments) == 0 {
			return SwitchingSpec{}, errors.New("switching trunk mode requires allowedSegments and forbids accessSegment")
		}
		if (spec.NativeSegment != nil) == spec.TaggedOnly {
			return SwitchingSpec{}, errors.New("switching trunk mode requires either nativeSegment or taggedOnly: true")
		}
		if spec.NativeSegment != nil && !slices.Contains(spec.AllowedSegments, *spec.NativeSegment) {
			return SwitchingSpec{}, errors.New("switching nativeSegment must be in allowedSegments")
		}
		allowed := slices.Clone(spec.AllowedSegments)
		slices.SortFunc(allowed, func(a, b NamedReference) int {
			return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Name, b.Name))
		})
		for i := 1; i < len(allowed); i++ {
			if allowed[i-1] == allowed[i] {
				return SwitchingSpec{}, fmt.Errorf("switching allowedSegments repeats %q in scope %q", allowed[i].Name, allowed[i].Scope)
			}
		}
		spec.AllowedSegments = allowed
	default:
		return SwitchingSpec{}, errors.New("unsupported switching mode. Use access or trunk")
	}
	return spec, nil
}

func normalizeIPv4(spec IPv4Spec) (IPv4Spec, error) {
	if len(spec.Addresses) == 0 {
		return IPv4Spec{}, errors.New("ipv4.addresses must contain at least one address and prefix length")
	}
	addresses := slices.Clone(spec.Addresses)
	for i, prefix := range addresses {
		if prefix.Addr().Is6() {
			return IPv4Spec{}, fmt.Errorf("ipv4.addresses[%d]: IPv6 interface addresses are unsupported", i)
		}
		if !prefix.IsValid() || !usableIPv4Host(prefix, prefix.Addr()) {
			return IPv4Spec{}, fmt.Errorf("ipv4.addresses[%d]: expected a usable IPv4 host address", i)
		}
	}
	slices.SortFunc(addresses, comparePrefixes)
	for i := 1; i < len(addresses); i++ {
		if addresses[i-1].Addr() == addresses[i].Addr() {
			return IPv4Spec{}, fmt.Errorf("ipv4.addresses repeats %s", addresses[i].Addr())
		}
	}
	spec.Addresses = addresses
	return spec, nil
}

func unicastIPv4(address netip.Addr) bool {
	return address.Is4() && !address.IsUnspecified() && !address.IsMulticast() && address != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

func usableIPv4Host(prefix netip.Prefix, address netip.Addr) bool {
	if !unicastIPv4(address) || !prefix.Contains(address) {
		return false
	}
	if prefix.Bits() >= 31 {
		return true
	}
	bytes := address.As4()
	value := binary.BigEndian.Uint32(bytes[:])
	hostMask := ^uint32(0) >> prefix.Bits()
	host := value & hostMask
	return host != 0 && host != hostMask
}

func (network networkResources) resolveInterfaceSettings(entry *CanonicalInterface, settings interfaceAssignments) error {
	if settings.switching.origin != "" && settings.ipv4.origin != "" {
		return fmt.Errorf("switching and IPv4 addressing are incompatible (%s and %s)", settings.switching.origin, settings.ipv4.origin)
	}
	if settings.switching.origin != "" {
		switching, err := network.resolveSwitching(settings.switching.value, entry.Target.Device)
		if err != nil {
			return fmt.Errorf("%s: %w", settings.switching.origin, err)
		}
		entry.Switching = &switching
	}
	if settings.ipv4.origin != "" {
		spec := settings.ipv4.value
		context, err := network.routingContext(spec.RoutingContext, entry.Target.Device)
		if err != nil {
			return fmt.Errorf("%s: %w", settings.ipv4.origin, err)
		}
		entry.IPv4 = &CanonicalIPv4{Addresses: spec.Addresses, RoutingContext: context}
	}
	return nil
}

func (network networkResources) segment(reference NamedReference, device ResourceID) (CanonicalSegment, error) {
	id, err := reference.resourceID(device.Workspace, SegmentKind)
	if err != nil {
		return CanonicalSegment{}, err
	}
	segment, exists := network.segments[id]
	if !exists {
		return CanonicalSegment{}, fmt.Errorf("unknown segment %q in scope %q", id.Name, id.Scope)
	}
	if len(segment.Members) != 0 && !slices.Contains(segment.Members, device) {
		return CanonicalSegment{}, fmt.Errorf("device %q is outside the members of segment %q", device.Name, id.Name)
	}
	return segment, nil
}

func (network networkResources) resolveSwitching(spec SwitchingSpec, device ResourceID) (CanonicalSwitching, error) {
	result := CanonicalSwitching{Mode: spec.Mode, TaggedOnly: spec.TaggedOnly}
	if spec.AccessSegment != nil {
		segment, err := network.segment(*spec.AccessSegment, device)
		if err != nil {
			return CanonicalSwitching{}, err
		}
		result.AccessSegment = &segment.ID
		return result, nil
	}
	for _, reference := range spec.AllowedSegments {
		segment, err := network.segment(reference, device)
		if err != nil {
			return CanonicalSwitching{}, err
		}
		result.AllowedSegments = append(result.AllowedSegments, segment.ID)
		if spec.NativeSegment != nil && reference == *spec.NativeSegment {
			result.NativeSegment = &segment.ID
		}
	}
	return result, nil
}

func validateDeviceVLANs(interfaces []CanonicalInterface, segments map[ResourceID]CanonicalSegment) error {
	type deviceVLAN struct {
		device ResourceID
		vlanID uint16
	}
	assigned := make(map[deviceVLAN]ResourceID)
	for _, entry := range interfaces {
		if entry.Switching == nil {
			continue
		}
		refs := entry.Switching.AllowedSegments
		if entry.Switching.AccessSegment != nil {
			refs = []ResourceID{*entry.Switching.AccessSegment}
		}
		for _, id := range refs {
			key := deviceVLAN{device: entry.Target.Device, vlanID: segments[id].VLANID}
			if previous, exists := assigned[key]; exists && previous != id {
				return fmt.Errorf("device %q: segments %q in scope %q and %q in scope %q both use VLAN %d", key.device.Name, previous.Name, previous.Scope, id.Name, id.Scope, key.vlanID)
			}
			assigned[key] = id
		}
	}
	return nil
}
