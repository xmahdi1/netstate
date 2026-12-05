package srlinux

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"slices"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

const (
	nativeRelease  = "v25.10.5-111-g6fbddec84ef"
	interfaceNode  = "srl_nokia-interfaces:interface"
	instanceNode   = "srl_nokia-network-instance:network-instance"
	routedIdentity = "srl_nokia-interfaces:routed"
)

type InterfaceOpener struct {
	target   driver.Target
	verifier *transport.Verifier
	auth     transport.GNMIAuthentication
	ports    map[intent.ResourceID]string
}

// NewInterfaceOpener binds inventory interfaces to one verified SR Linux
// endpoint. Inventory resource IDs cannot select native paths directly.
func NewInterfaceOpener(device intent.CanonicalDevice, verifier *transport.Verifier, auth transport.GNMIAuthentication) (*InterfaceOpener, error) {
	if verifier == nil || device.Driver != ID || device.ID.Kind != intent.DeviceKind ||
		auth.CredentialRef != device.CredentialRef || auth.CredentialRef.Validate() != nil {
		return nil, discovery.ErrInvalidEnrollment
	}
	ports := make(map[intent.ResourceID]string, len(device.Interfaces))
	used := make(map[intent.NativeInterface]bool, len(device.Interfaces))
	for _, binding := range device.Interfaces {
		id := intent.ResourceID{Workspace: device.ID.Workspace, ResourceRef: intent.ResourceRef{
			Kind: intent.InterfaceKind, Scope: device.ID.Scope, Name: binding.Name,
		}}
		if _, exists := ports[id]; exists || !binding.Name.Valid() || !portName.MatchString(string(binding.Native)) || used[binding.Native] {
			return nil, discovery.ErrInvalidEnrollment
		}
		used[binding.Native] = true
		ports[id] = string(binding.Native)
	}
	return &InterfaceOpener{
		target: driver.Target{Device: device.ID, Capability: interfaceDiscovery}, verifier: verifier, auth: auth, ports: ports,
	}, nil
}

func (o *InterfaceOpener) OpenReadOnly(ctx context.Context, target driver.Target) (discovery.ReadSession, error) {
	if target != o.target {
		return nil, discovery.ErrDenied
	}
	client, err := openVerifiedLab(ctx, o.verifier, target.Device, o.auth)
	if err != nil {
		return nil, err
	}
	return &interfaceSession{client: client, identity: discovery.Identity{
		Fingerprint: o.auth.Fingerprint, Platform: Platform, OSRelease: Release,
	}, ports: o.ports}, nil
}

func openVerifiedLab(ctx context.Context, verifier *transport.Verifier, device intent.ResourceID, auth transport.GNMIAuthentication) (*transport.GNMIReader, error) {
	client, err := verifier.OpenGNMI(ctx, device, auth)
	if err != nil {
		return nil, err
	}
	if err := verifyProfile(ctx, client); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

func verifyProfile(ctx context.Context, client gnmiGetter) error {
	version, err := readString(ctx, client, gnmi.GetRequest_STATE,
		pathElem("srl_nokia-system:system"), pathElem("srl_nokia-system-info:information"), pathElem("version"))
	if err != nil {
		return err
	}
	if version == nil || *version != nativeRelease {
		return discovery.ErrIdentityMismatch
	}
	chassis, err := readString(ctx, client, gnmi.GetRequest_STATE,
		pathElem("srl_nokia-platform:platform"), pathElem("srl_nokia-platform-chassis:chassis"), pathElem("type"))
	if err != nil {
		return err
	}
	if chassis == nil || *chassis != "7220 IXR-D3" {
		return discovery.ErrIdentityMismatch
	}
	return nil
}

type interfaceSession struct {
	client   *transport.GNMIReader
	identity discovery.Identity
	ports    map[intent.ResourceID]string
}

func (s *interfaceSession) Identity(ctx context.Context) (discovery.Identity, error) {
	if err := ctx.Err(); err != nil {
		return discovery.Identity{}, err
	}
	return s.identity, nil
}

func (s *interfaceSession) Close() error { return s.client.Close() }

func (s *interfaceSession) ReadResource(ctx context.Context, id intent.ResourceID, fields []intent.ManagedField) ([]byte, error) {
	port, ok := s.ports[id]
	if !ok {
		return nil, discovery.ErrDenied
	}
	link := keyedElem(interfaceNode, "name", port)
	var reply interfaceReading
	var err error
	if slices.Contains(fields, "adminState") {
		reply.Admin, err = readString(ctx, s.client, gnmi.GetRequest_CONFIG, link, pathElem("admin-state"))
		if err != nil {
			return nil, err
		}
	}
	if slices.Contains(fields, "ipv4") {
		reply.IPv4, err = readInterfaceIPv4(ctx, s.client, port)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(reply)
}

func readInterfaceIPv4(ctx context.Context, client gnmiGetter, port string) (json.RawMessage, error) {
	const config = gnmi.GetRequest_CONFIG
	link, sub := keyedElem(interfaceNode, "name", port), keyedElem("subinterface", "index", "0")
	kind, err := readString(ctx, client, config, link, sub, pathElem("type"))
	if err != nil || kind == nil || *kind != routedIdentity {
		return nil, err
	}
	admin, err := readString(ctx, client, config, link, sub, pathElem("admin-state"))
	if err != nil || admin == nil || *admin != "enable" {
		return nil, err
	}
	vlan, err := readExact(ctx, client, config, link, sub, pathElem("srl_nokia-interfaces-vlans:vlan"))
	if err != nil || vlan == nil {
		return nil, err
	}
	var tags map[string]json.RawMessage
	if err := jsonv2.Unmarshal(vlan, &tags); err != nil {
		return nil, discovery.ErrInvalidObservation
	}
	if tags == nil || len(tags) > 0 {
		return nil, nil
	}
	instance := keyedElem(instanceNode, "name", "default")
	attachment, err := readExact(ctx, client, config, instance, keyedElem("interface", "name", port+".0"))
	if err != nil || attachment == nil {
		return nil, err
	}
	var member map[string]json.RawMessage
	if err := jsonv2.Unmarshal(attachment, &member); err != nil {
		return nil, discovery.ErrInvalidObservation
	}
	if member == nil {
		return nil, nil
	}
	return readExact(ctx, client, config, link, sub, pathElem("ipv4"))
}
