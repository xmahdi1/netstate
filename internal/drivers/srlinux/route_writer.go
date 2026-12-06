package srlinux

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

const writeStaticRoute = "change-static-route"

// RouteNextHop binds a preconfigured direct group to a gateway and the
// independently enrolled egress. This writer never changes next-hop groups.
type RouteNextHop struct {
	Group   string
	Gateway netip.Addr
	Egress  intent.InterfaceBinding
}

type RouteWriteScope struct {
	Resource intent.ResourceID
	NextHops []RouteNextHop
}

type staticRouteChange struct {
	Prefix netip.Prefix `json:"prefix"`
	Before string       `json:"before,omitempty"`
	After  string       `json:"after,omitempty"`
}

// StaticRouteWriter changes exactly one enrolled route per transaction. Its
// caller approves the entire route, verifies gateway resolution and management
// reachability, and keeps the execution lock through readback.
type StaticRouteWriter struct {
	opener *StaticRouteOpener
	writer writeSession
	scope  map[intent.ResourceID]map[string]RouteNextHop
}

func NewStaticRouteWriter(opener *StaticRouteOpener, interfaces *InterfaceOpener, auth transport.GNMIWriteAuthentication,
	scope []RouteWriteScope) (*StaticRouteWriter, error) {
	if opener == nil || interfaces == nil || interfaces.target.Device != opener.target.Device ||
		interfaces.auth != opener.auth || interfaces.verifier != opener.verifier ||
		!opener.fullView || !validWriteAccount(opener.auth, auth) || len(scope) == 0 {
		return nil, discovery.ErrInvalidEnrollment
	}
	w := &StaticRouteWriter{opener: opener, writer: writeSession{verifier: opener.verifier, device: opener.target.Device, auth: auth},
		scope: make(map[intent.ResourceID]map[string]RouteNextHop)}
	for _, entry := range scope {
		if !opener.prefixes[entry.Resource].IsValid() || w.scope[entry.Resource] != nil || len(entry.NextHops) == 0 {
			return nil, discovery.ErrInvalidEnrollment
		}
		groups := make(map[string]RouteNextHop, len(entry.NextHops))
		gateways := make(map[netip.Addr]bool, len(entry.NextHops))
		for _, hop := range entry.NextHops {
			port := intent.ResourceID{Workspace: opener.target.Device.Workspace, ResourceRef: intent.ResourceRef{
				Kind: intent.InterfaceKind, Scope: opener.target.Device.Scope, Name: hop.Egress.Name,
			}}
			if !nextHopGroupName.MatchString(hop.Group) || !validIPv4Host(netip.PrefixFrom(hop.Gateway, 32)) ||
				!portName.MatchString(string(hop.Egress.Native)) || interfaces.ports[port] != string(hop.Egress.Native) ||
				groups[hop.Group].Group != "" || gateways[hop.Gateway] {
				return nil, discovery.ErrInvalidEnrollment
			}
			groups[hop.Group], gateways[hop.Gateway] = hop, true
		}
		w.scope[entry.Resource] = groups
	}
	return w, nil
}

func (w *StaticRouteWriter) Target() driver.Target {
	return driver.Target{Device: w.opener.target.Device, Capability: writeCapability(routeDiscovery)}
}

func (w *StaticRouteWriter) Plan(ctx context.Context, request driver.PlanRequest) ([]driver.NativeOperation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	groups := w.scope[request.Resource]
	if request.Target != w.Target() || groups == nil {
		return nil, discovery.ErrDenied
	}
	change := staticRouteChange{Prefix: w.opener.prefixes[request.Resource]}
	var ok bool
	change.Before, ok = w.routeGroup(request.Resource, change.Prefix, groups, request.Before)
	if !ok {
		return nil, driver.ErrUnsupportedFeature
	}
	change.After, ok = w.routeGroup(request.Resource, change.Prefix, groups, request.After)
	if kind := change.kind(); !ok || kind == "" || kind != request.Change {
		return nil, driver.ErrUnsupportedFeature
	}
	return encodeWrite(request.Resource, writeStaticRoute, change)
}

func (w *StaticRouteWriter) Execute(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	rejected := driver.MutationResult{Outcome: driver.OutcomeNotApplied}
	op := request.Operation
	groups := w.scope[op.Resource]
	if request.Target != w.Target() || groups == nil {
		return rejected, discovery.ErrDenied
	}
	var change staticRouteChange
	if op.Kind != writeStaticRoute || len(op.Payload) > 4096 || !decodeWriteValue(op.Payload, &change) ||
		change.Prefix != w.opener.prefixes[op.Resource] || change.kind() == "" ||
		(change.Before != "" && groups[change.Before].Group == "") || (change.After != "" && groups[change.After].Group == "") {
		return rejected, driver.ErrUnsupportedFeature
	}
	instance := keyedElem(instanceNode, "name", "default")
	path := []*gnmi.PathElem{instance, pathElem("srl_nokia-static-routes:static-routes"),
		keyedElem("route", "prefix", change.Prefix.String())}
	mutation := &gnmi.SetRequest{}
	switch change.kind() {
	case driver.ChangeCreate:
		data, _ := json.Marshal(map[string]string{
			"prefix": change.Prefix.String(), "admin-state": "enable", "next-hop-group": change.After,
		})
		mutation.Update = []*gnmi.Update{updateJSON(data, path...)}
	case driver.ChangeUpdate:
		data, _ := json.Marshal(change.After)
		mutation.Update = []*gnmi.Update{updateJSON(data, append(slices.Clone(path), pathElem("next-hop-group"))...)}
	case driver.ChangeDelete:
		mutation.Delete = []*gnmi.Path{{Elem: path}}
	}
	return w.writer.apply(ctx, mutation, func(reader gnmiGetter, after bool) error {
		want := change.Before
		if after {
			want = change.After
		} else if change.After != "" {
			if err := verifyDirectGroup(ctx, reader, instance, groups[change.After]); err != nil {
				return err
			}
		}
		result, err := readExactReply(ctx, reader, gnmi.GetRequest_CONFIG, path...)
		if err != nil {
			return err
		}
		if want == "" && result.empty {
			if after {
				return nil
			}
			empty, err := routeRIBEmpty(ctx, reader, instance, change.Prefix)
			if err != nil {
				return err
			}
			if empty {
				return nil
			}
		}
		if want == "" || len(result.updates) != 1 {
			return ErrWritePrecondition
		}
		route, group, err := decodeStaticRoute(result.updates[0].value, change.Prefix)
		if err != nil {
			return err
		}
		if route.State != intent.ObservationPresent || group != want {
			return ErrWritePrecondition
		}
		return verifyDirectGroup(ctx, reader, instance, groups[want])
	})
}

func verifyDirectGroup(ctx context.Context, reader gnmiGetter, instance *gnmi.PathElem, hop RouteNextHop) error {
	data, err := readExact(ctx, reader, gnmi.GetRequest_CONFIG, instance, pathElem("srl_nokia-next-hop-groups:next-hop-groups"),
		keyedElem("group", "name", hop.Group))
	if err != nil {
		return err
	}
	if data == nil {
		return ErrWritePrecondition
	}
	actual, err := decodeNextHop(data, hop.Group)
	if err != nil {
		return err
	}
	if actual != hop.Gateway {
		return ErrWritePrecondition
	}
	addresses, err := readWriteAddresses(ctx, reader, string(hop.Egress.Native), true)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(addresses, func(prefix netip.Prefix) bool {
		return prefix.Addr() != hop.Gateway && prefix.Contains(hop.Gateway)
	}) {
		return ErrWritePrecondition
	}
	return nil
}

func (c staticRouteChange) kind() driver.ChangeKind {
	switch {
	case c.Before == "" && c.After != "":
		return driver.ChangeCreate
	case c.Before != "" && c.After == "":
		return driver.ChangeDelete
	case c.Before != "" && c.After != "" && c.Before != c.After:
		return driver.ChangeUpdate
	default:
		return ""
	}
}

func (w *StaticRouteWriter) routeGroup(resource intent.ResourceID, prefix netip.Prefix,
	groups map[string]RouteNextHop, fields []driver.ObservedField) (string, bool) {
	if len(fields) != 4 {
		return "", false
	}
	state := fields[0].State
	if state != intent.ObservationAbsent && state != intent.ObservationPresent {
		return "", false
	}
	var gateway netip.Addr
	var egress intent.CanonicalEndpoint
	seen := make(map[intent.ManagedField]bool, 4)
	for _, field := range fields {
		if field.Resource != resource || seen[field.Field] || field.State != state ||
			(state == intent.ObservationAbsent && len(field.Value) != 0) {
			return "", false
		}
		seen[field.Field] = true
		switch field.Field {
		case "destination":
			var destination netip.Prefix
			if state == intent.ObservationPresent && (!decodeWriteValue(field.Value, &destination) || destination != prefix) {
				return "", false
			}
		case "nextHop":
			if state == intent.ObservationPresent && !decodeWriteValue(field.Value, &gateway) {
				return "", false
			}
		case "egress":
			if state == intent.ObservationPresent && (!decodeWriteValue(field.Value, &egress) || egress.Device != w.Target().Device) {
				return "", false
			}
		case "routingContext":
			if state == intent.ObservationPresent && strings.TrimSpace(string(field.Value)) != "null" {
				return "", false
			}
		default:
			return "", false
		}
	}
	if state == intent.ObservationAbsent {
		return "", true
	}
	for _, hop := range groups {
		if hop.Gateway == gateway && hop.Egress == egress.Interface {
			return hop.Group, true
		}
	}
	return "", false
}
