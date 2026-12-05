package srlinux

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/netip"
	"slices"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

type StaticRouteOpener struct {
	target   driver.Target
	verifier *transport.Verifier
	auth     transport.GNMIAuthentication
	prefixes map[intent.ResourceID]netip.Prefix
	fullView bool
}

// RouteEnrollment records trusted bindings and account coverage.
// CompleteReadAccess requires independent confirmation that the enrolled
// account can read both route models for all enrolled prefixes.
type RouteEnrollment struct {
	Prefixes           map[intent.ResourceID]netip.Prefix
	CompleteReadAccess bool
}

// NewStaticRouteOpener binds logical static route IDs to trusted IPv4 prefixes
// in the default network instance.
func NewStaticRouteOpener(device intent.CanonicalDevice, verifier *transport.Verifier, auth transport.GNMIAuthentication, enrollment RouteEnrollment) (*StaticRouteOpener, error) {
	if verifier == nil || device.Driver != ID || device.ID.Kind != intent.DeviceKind || len(enrollment.Prefixes) == 0 ||
		auth.CredentialRef != device.CredentialRef || auth.CredentialRef.Validate() != nil {
		return nil, discovery.ErrInvalidEnrollment
	}
	bindings := make(map[intent.ResourceID]netip.Prefix, len(enrollment.Prefixes))
	used := make(map[netip.Prefix]bool, len(enrollment.Prefixes))
	for id, prefix := range enrollment.Prefixes {
		if id.Workspace != device.ID.Workspace || id.Kind != intent.StaticRouteKind || !id.Name.Valid() ||
			(id.Scope != "" && !id.Scope.Valid()) || !validRoutePrefix(prefix) || used[prefix] {
			return nil, discovery.ErrInvalidEnrollment
		}
		used[prefix] = true
		bindings[id] = prefix
	}
	return &StaticRouteOpener{
		target: driver.Target{Device: device.ID, Capability: routeDiscovery}, verifier: verifier,
		auth: auth, prefixes: bindings, fullView: enrollment.CompleteReadAccess,
	}, nil
}

func (o *StaticRouteOpener) OpenReadOnly(ctx context.Context, target driver.Target) (discovery.ReadSession, error) {
	if target != o.target {
		return nil, discovery.ErrDenied
	}
	client, err := openVerifiedLab(ctx, o.verifier, target.Device, o.auth)
	if err != nil {
		return nil, err
	}
	return &routeSession{client: client, identity: discovery.Identity{
		Fingerprint: o.auth.Fingerprint, Platform: Platform, OSRelease: Release,
	}, prefixes: o.prefixes, fullView: o.fullView}, nil
}

type routeSession struct {
	client   *transport.GNMIReader
	identity discovery.Identity
	prefixes map[intent.ResourceID]netip.Prefix
	fullView bool
}

func (s *routeSession) Identity(ctx context.Context) (discovery.Identity, error) {
	if err := ctx.Err(); err != nil {
		return discovery.Identity{}, err
	}
	return s.identity, nil
}

func (s *routeSession) Close() error { return s.client.Close() }

func (s *routeSession) ReadResource(ctx context.Context, id intent.ResourceID, fields []intent.ManagedField) ([]byte, error) {
	prefix, bound := s.prefixes[id]
	if !bound {
		return nil, discovery.ErrDenied
	}
	reply, err := readRoute(ctx, s.client, prefix, fields, s.fullView)
	if err != nil {
		return nil, err
	}
	return json.Marshal(reply)
}

func readRoute(ctx context.Context, client gnmiGetter, prefix netip.Prefix, fields []intent.ManagedField, fullView bool) (routeReading, error) {
	result := routeReading{Prefix: prefix}
	instance := keyedElem(instanceNode, "name", "default")
	config, err := readExactReply(ctx, client, gnmi.GetRequest_CONFIG, instance, pathElem("srl_nokia-static-routes:static-routes"),
		keyedElem("route", "prefix", prefix.String()))
	if err != nil {
		return result, err
	}
	if config.empty {
		// SR Linux can acknowledge an RBAC-filtered read with an empty reply.
		// Only a trusted enrollment can establish that both reads are complete.
		if !fullView {
			return result, nil
		}
		empty, err := routeRIBEmpty(ctx, client, instance, prefix)
		if err != nil {
			return result, err
		}
		if empty {
			result.State = intent.ObservationAbsent
		}
		return result, nil
	}
	if len(config.updates) == 0 {
		return result, nil
	}
	result, group, err := decodeStaticRoute(config.updates[0].value, prefix)
	if err != nil || group == "" || !slices.Contains(fields, "nextHop") {
		return result, err
	}
	data, err := readExact(ctx, client, gnmi.GetRequest_CONFIG, instance, pathElem("srl_nokia-next-hop-groups:next-hop-groups"),
		keyedElem("group", "name", group))
	if err != nil || data == nil {
		return result, err
	}
	result.Gateway, err = decodeNextHop(data, group)
	return result, err
}

func routeRIBEmpty(ctx context.Context, client gnmiGetter, instance *gnmi.PathElem, prefix netip.Prefix) (bool, error) {
	table := []*gnmi.PathElem{instance, pathElem("route-table"), pathElem("srl_nokia-ip-route-tables:ipv4-unicast")}
	path := append(slices.Clone(table), keyedElem("route", "ipv4-prefix", prefix.String()))
	reply, err := readNative(ctx, client, gnmi.GetRequest_STATE, path)
	if err != nil || len(reply.updates) == 0 {
		return reply.empty, err
	}
	// With the prefix key alone, this build returns a list under the table
	// path. Validate every entry before accepting it as a scoped reply.
	if len(reply.updates) != 1 || !samePath(reply.updates[0].path, table) {
		return false, discovery.ErrInvalidObservation
	}
	var data struct {
		Routes []struct {
			Prefix string `json:"ipv4-prefix"`
		} `json:"route"`
	}
	if err := jsonv2.Unmarshal(reply.updates[0].value, &data); err != nil {
		return false, discovery.ErrInvalidObservation
	}
	for _, entry := range data.Routes {
		if entry.Prefix != "" && entry.Prefix != prefix.String() {
			return false, discovery.ErrInvalidObservation
		}
	}
	return false, nil
}
