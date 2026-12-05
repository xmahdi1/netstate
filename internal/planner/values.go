package planner

import (
	"bytes"
	"cmp"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/netip"
	"slices"

	"github.com/xmahdi1/netstate/internal/intent"
)

func normalizeValue(field Field, data json.RawMessage) (json.RawMessage, bool) {
	var value any
	switch field.Name {
	case "adminState":
		value = new(intent.AdminState)
	case "description":
		value = new(string)
	case "mtu", "vlanId":
		value = new(uint16)
	case "ipv4":
		value = new(intent.CanonicalIPv4)
	case "switching":
		value = new(intent.CanonicalSwitching)
	case "destination":
		value = new(netip.Prefix)
	case "nextHop":
		value = new(netip.Addr)
	case "egress":
		value = new(intent.CanonicalEndpoint)
	case "routingContext":
		value = new(*intent.ResourceID)
	default:
		return nil, false
	}
	if (field.Name != "routingContext" && bytes.Equal(bytes.TrimSpace(data), []byte("null"))) ||
		jsonv2.Unmarshal(data, value, jsonv2.RejectUnknownMembers(true)) != nil || !normalizeTypedValue(field, value) {
		return nil, false
	}
	out, err := json.Marshal(value)
	return out, err == nil
}

func normalizeTypedValue(field Field, value any) bool {
	workspace := field.Device.Workspace
	switch v := value.(type) {
	case *intent.AdminState:
		return *v == intent.AdminUp || *v == intent.AdminDown
	case *uint16:
		if field.Name == "mtu" {
			return *v >= 68
		}
		return *v >= 1 && *v <= 4094
	case *intent.CanonicalIPv4:
		return validRoutingContext(v.RoutingContext, workspace) && normalizePrefixes(v.Addresses)
	case *intent.CanonicalSwitching:
		return normalizeSwitching(v, workspace)
	case *netip.Prefix:
		return v.Addr().Is4() && *v == v.Masked()
	case *netip.Addr:
		return v.Is4() && !v.IsUnspecified() && !v.IsMulticast() && *v != netip.AddrFrom4([4]byte{255, 255, 255, 255})
	case *intent.CanonicalEndpoint:
		return v.Device == field.Device && v.Interface.Name.Valid() && v.Interface.Native != ""
	case **intent.ResourceID:
		return validRoutingContext(*v, workspace)
	default:
		return true
	}
}

func normalizePrefixes(prefixes []netip.Prefix) bool {
	if len(prefixes) == 0 {
		return false
	}
	for _, prefix := range prefixes {
		if !prefix.Addr().Is4() {
			return false
		}
	}
	slices.SortFunc(prefixes, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	})
	for i := 1; i < len(prefixes); i++ {
		if prefixes[i-1].Addr() == prefixes[i].Addr() {
			return false
		}
	}
	return true
}

func normalizeSwitching(value *intent.CanonicalSwitching, workspace intent.Name) bool {
	switch value.Mode {
	case intent.SwitchAccess:
		return value.AccessSegment != nil && validResource(*value.AccessSegment, workspace, intent.SegmentKind) &&
			len(value.AllowedSegments) == 0 && value.NativeSegment == nil && !value.TaggedOnly
	case intent.SwitchTrunk:
		if value.AccessSegment != nil || len(value.AllowedSegments) == 0 ||
			(value.NativeSegment != nil) == value.TaggedOnly {
			return false
		}
		slices.SortFunc(value.AllowedSegments, compareResource)
		for i, segment := range value.AllowedSegments {
			if !validResource(segment, workspace, intent.SegmentKind) || (i > 0 && value.AllowedSegments[i-1] == segment) {
				return false
			}
		}
		return value.NativeSegment == nil || slices.Contains(value.AllowedSegments, *value.NativeSegment)
	default:
		return false
	}
}

func validRoutingContext(id *intent.ResourceID, workspace intent.Name) bool {
	return id == nil || validResource(*id, workspace, intent.RoutingInstanceKind)
}

func validResource(id intent.ResourceID, workspace intent.Name, kind intent.Kind) bool {
	return id.Workspace == workspace && id.Kind == kind && id.Name.Valid() && (id.Scope == "" || id.Scope.Valid())
}
