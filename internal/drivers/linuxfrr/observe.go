package linuxfrr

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

const (
	interfacePlatform  driver.Platform  = "linux-netns"
	interfaceRelease   driver.OSRelease = "7.0.0-42-generic+iproute2-6.19.0"
	interfaceTransport driver.Transport = "local-iproute2"
)

var interfaceDiscovery = driver.CapabilityRequest{
	Platform: interfacePlatform, OSRelease: interfaceRelease, Feature: driver.FeatureInterface,
	Transport: interfaceTransport, Operation: driver.OperationDiscover, Mode: intent.ModeScoped,
}

type interfaceReply struct {
	Index     int            `json:"ifindex"`
	Name      string         `json:"ifname"`
	Flags     []string       `json:"flags"`
	MTU       *uint32        `json:"mtu"`
	Master    string         `json:"master"`
	Addresses []addressReply `json:"addr_info"`
}

type addressReply struct {
	Family  string `json:"family"`
	Local   string `json:"local"`
	Bits    *int   `json:"prefixlen"`
	Peer    string `json:"peer"`
	Dynamic bool   `json:"dynamic"`
}

func decodeInterface(data []byte) (interfaceReply, error) {
	var records []interfaceReply
	if err := jsonv2.Unmarshal(data, &records); err != nil || len(records) != 1 ||
		records[0].Index <= 0 || !interfaceName.MatchString(records[0].Name) {
		return interfaceReply{}, discovery.ErrInvalidObservation
	}
	return records[0], nil
}

func (d Driver) Observe(ctx context.Context, request driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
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
		return observeStaticRoutes(ctx, request, reader)
	default:
		return driver.Observation{}, driver.ErrUnsupportedFeature
	}
}

func observeInterfaces(ctx context.Context, request driver.ObservationRequest, reader driver.ObservationReader) (driver.Observation, error) {
	records := make(map[intent.ResourceID]interfaceReply)
	observation := driver.Observation{Device: request.Target.Device}
	for _, scope := range request.Scope {
		if scope.Resource.Kind != intent.InterfaceKind {
			return driver.Observation{}, driver.ErrUnsupportedFeature
		}
		for _, field := range scope.Fields {
			if err := ctx.Err(); err != nil {
				return driver.Observation{}, err
			}
			if field != "adminState" && field != "mtu" && field != "ipv4" {
				continue
			}
			record, present := records[scope.Resource]
			if !present {
				data, err := reader.ReadResource(scope.Resource)
				if err != nil {
					return driver.Observation{}, err
				}
				record, err = decodeInterface(data)
				if err != nil {
					return driver.Observation{}, err
				}
				records[scope.Resource] = record
			}
			value, err := record.field(scope.Resource, field)
			if err != nil {
				return driver.Observation{}, err
			}
			observation.Fields = append(observation.Fields, value)
		}
	}
	return observation, nil
}

func (reply interfaceReply) field(resource intent.ResourceID, name intent.ManagedField) (driver.ObservedField, error) {
	result := driver.ObservedField{Resource: resource, Field: name, State: intent.ObservationUnknown}
	var value any
	switch name {
	case "adminState":
		if reply.Flags == nil {
			return result, nil
		}
		value = intent.AdminDown
		if slices.Contains(reply.Flags, "UP") {
			value = intent.AdminUp
		}
	case "mtu":
		if reply.MTU == nil || *reply.MTU < 68 || *reply.MTU > 65535 {
			return result, nil
		}
		value = *reply.MTU
	case "ipv4":
		addresses, known, err := reply.ipv4()
		if err != nil || !known {
			return result, err
		}
		if len(addresses) == 0 {
			result.State = intent.ObservationAbsent
			return result, nil
		}
		value = intent.CanonicalIPv4{Addresses: addresses}
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return result, discovery.ErrInvalidObservation
	}
	result.State, result.Value = intent.ObservationPresent, payload
	return result, nil
}

func (reply interfaceReply) ipv4() ([]netip.Prefix, bool, error) {
	if reply.Addresses == nil || reply.Master != "" {
		return nil, false, nil
	}
	var addresses []netip.Prefix
	known := true
	for _, entry := range reply.Addresses {
		switch entry.Family {
		case "inet6":
			continue
		case "inet":
		default:
			known = false
			continue
		}
		address, err := netip.ParseAddr(entry.Local)
		if err != nil || !address.Is4() || entry.Bits == nil || *entry.Bits < 0 || *entry.Bits > 32 {
			return nil, false, discovery.ErrInvalidObservation
		}
		if entry.Peer != "" || entry.Dynamic {
			known = false
		}
		addresses = append(addresses, netip.PrefixFrom(address, *entry.Bits))
	}
	slices.SortFunc(addresses, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	})
	for i := 1; i < len(addresses); i++ {
		if addresses[i-1].Addr() == addresses[i].Addr() {
			return nil, false, discovery.ErrInvalidObservation
		}
	}
	return addresses, known, nil
}
