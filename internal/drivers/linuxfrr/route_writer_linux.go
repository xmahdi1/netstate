package linuxfrr

import (
	"context"
	"errors"
	"net/netip"
	"strings"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var (
	ErrRouteChanged = errors.New("FRRouting route does not match the reviewed precondition")
	ErrRouteWrite   = errors.New("FRRouting did not confirm the requested route change")
)

var routeApply = driver.CapabilityRequest{
	Platform: Platform, OSRelease: Release, Transport: "local-frr-vty",
	Feature: driver.FeatureStaticRoute, Operation: driver.OperationApply, Mode: intent.ModeScoped,
}

const changeFRRRoute = "change-static-route"

var routeFields = []intent.ManagedField{"destination", "nextHop", "egress", "routingContext"}

type staticRouteHop struct {
	Gateway netip.Addr              `json:"gateway"`
	Egress  intent.InterfaceBinding `json:"egress"`
}

type staticRouteChange struct {
	Prefix netip.Prefix    `json:"prefix"`
	Before *staticRouteHop `json:"before"`
	After  *staticRouteHop `json:"after"`
}

// LocalStaticRouteWriter changes only individually enrolled IPv4 prefixes.
// The trusted caller must authorize the entire route before dispatch and
// hold the workspace execution lock.
type LocalStaticRouteWriter struct {
	opener *LocalStaticRouteOpener
	scope  map[intent.ResourceID]netip.Prefix
}

func NewLocalStaticRouteWriter(opener *LocalStaticRouteOpener, scope []intent.ResourceID) (*LocalStaticRouteWriter, error) {
	if opener == nil || len(scope) == 0 {
		return nil, discovery.ErrInvalidEnrollment
	}
	writer := &LocalStaticRouteWriter{opener: opener, scope: make(map[intent.ResourceID]netip.Prefix, len(scope))}
	for _, resource := range scope {
		prefix, bound := opener.prefixes[resource]
		if !bound || writer.scope[resource].IsValid() {
			return nil, discovery.ErrInvalidEnrollment
		}
		writer.scope[resource] = prefix
	}
	return writer, nil
}

func (w *LocalStaticRouteWriter) Target() driver.Target {
	return driver.Target{Device: w.opener.target.Device, Capability: routeApply}
}

// Plan binds a complete before and after route to the exact enrolled prefix.
// All four route fields must be known, including confirmed absence on create.
func (w *LocalStaticRouteWriter) Plan(ctx context.Context, request driver.PlanRequest) ([]driver.NativeOperation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prefix, bound := w.scope[request.Resource]
	if request.Target != w.Target() || !bound {
		return nil, discovery.ErrDenied
	}
	change := staticRouteChange{Prefix: prefix}
	var ok bool
	change.Before, ok = w.routeHop(request.Resource, prefix, request.Before)
	if !ok {
		return nil, driver.ErrUnsupportedFeature
	}
	change.After, ok = w.routeHop(request.Resource, prefix, request.After)
	if kind := change.kind(); !ok || kind == "" || kind != request.Change {
		return nil, driver.ErrUnsupportedFeature
	}
	return singleNativeOperation(changeFRRRoute, request.Resource, change)
}

func (w *LocalStaticRouteWriter) Execute(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	rejected := driver.MutationResult{Outcome: driver.OutcomeNotApplied}
	change, err := w.parse(request)
	if err != nil {
		return rejected, err
	}
	session, err := w.opener.openVerifiedSession(ctx)
	if err != nil {
		return rejected, err
	}
	defer session.Close()
	data, err := session.ReadResource(ctx, request.Operation.Resource, routeFields)
	if err != nil {
		return rejected, err
	}
	var current routeReading
	if !decodeWrite(data, &current) || !matchesRoute(current, current.State == intent.ObservationAbsent, change.Before) {
		return rejected, ErrRouteChanged
	}
	for _, command := range []string{"enable", "configure terminal"} {
		reply, status, err := session.mgmtd.query(ctx, command)
		if err != nil {
			return rejected, err
		}
		if !acceptedFRRReply(reply, status) {
			return rejected, ErrRouteWrite
		}
	}
	running, absent, err := session.runningRoute(ctx, change.Prefix, true)
	if err != nil {
		return rejected, err
	}
	if !matchesRoute(running, absent, change.Before) {
		return rejected, ErrRouteChanged
	}
	if change.Before != nil {
		result, err := applyFRRRoute(ctx, session, change.Prefix, change.Before, nil)
		if err != nil || change.After == nil {
			return result, err
		}
	}
	result, err := applyFRRRoute(ctx, session, change.Prefix, nil, change.After)
	if change.Before != nil && result.Outcome == driver.OutcomeNotApplied {
		// The old route was removed and the replacement was refused.
		result.Outcome = driver.OutcomePartial
	}
	return result, err
}

func (w *LocalStaticRouteWriter) parse(request driver.OperationRequest) (staticRouteChange, error) {
	op := request.Operation
	prefix, bound := w.scope[op.Resource]
	if request.Target != w.Target() || !bound {
		return staticRouteChange{}, discovery.ErrDenied
	}
	var change staticRouteChange
	if op.Kind != changeFRRRoute || len(op.Payload) > 4096 || !decodeWrite(op.Payload, &change) ||
		change.Prefix != prefix || change.kind() == "" || !w.validHop(change.Before) || !w.validHop(change.After) {
		return staticRouteChange{}, driver.ErrUnsupportedFeature
	}
	return change, nil
}

func (change staticRouteChange) kind() driver.ChangeKind {
	switch {
	case change.Before == nil && change.After != nil:
		return driver.ChangeCreate
	case change.Before != nil && change.After == nil:
		return driver.ChangeDelete
	case change.Before != nil && change.After != nil && *change.Before != *change.After:
		return driver.ChangeUpdate
	default:
		return ""
	}
}

func (w *LocalStaticRouteWriter) routeHop(resource intent.ResourceID, prefix netip.Prefix, fields []driver.ObservedField) (*staticRouteHop, bool) {
	if len(fields) != len(routeFields) {
		return nil, false
	}
	var hop staticRouteHop
	state := fields[0].State
	if state != intent.ObservationPresent && state != intent.ObservationAbsent {
		return nil, false
	}
	seen := make(map[intent.ManagedField]bool, len(routeFields))
	for _, field := range fields {
		if field.Resource != resource || field.State != state || seen[field.Field] {
			return nil, false
		}
		seen[field.Field] = true
		if state == intent.ObservationAbsent && len(field.Value) != 0 {
			return nil, false
		}
		switch field.Field {
		case "destination":
			var observed netip.Prefix
			if state == intent.ObservationPresent && (!decodeWrite(field.Value, &observed) || observed != prefix) {
				return nil, false
			}
		case "nextHop":
			if state == intent.ObservationPresent && !decodeWrite(field.Value, &hop.Gateway) {
				return nil, false
			}
		case "egress":
			if state == intent.ObservationPresent {
				var endpoint intent.CanonicalEndpoint
				if !decodeWrite(field.Value, &endpoint) || endpoint.Device != w.Target().Device {
					return nil, false
				}
				hop.Egress = endpoint.Interface
			}
		case "routingContext":
			if state == intent.ObservationPresent && strings.TrimSpace(string(field.Value)) != "null" {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	if state == intent.ObservationAbsent {
		return nil, true
	}
	return &hop, w.validHop(&hop)
}

func (w *LocalStaticRouteWriter) validHop(hop *staticRouteHop) bool {
	if hop == nil {
		return true
	}
	binding, enrolled := w.opener.bindings[hop.Egress.Native]
	gateway := hop.Gateway
	return enrolled && binding == hop.Egress && !strings.EqualFold(string(hop.Egress.Native), "Null0") &&
		gateway.Is4() && !gateway.IsUnspecified() && !gateway.IsMulticast() && gateway != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

func applyFRRRoute(ctx context.Context, session *localStaticRouteSession, prefix netip.Prefix, before, after *staticRouteHop) (driver.MutationResult, error) {
	if err := ctx.Err(); err != nil {
		return driver.MutationResult{Outcome: driver.OutcomeNotApplied}, err
	}
	hop, command := after, "ip route "
	if after == nil {
		hop, command = before, "no ip route "
	}
	command += prefix.String() + " " + hop.Gateway.String() + " " + string(hop.Egress.Native)
	reply, status, err := session.mgmtd.query(ctx, command)
	if err != nil {
		return driver.MutationResult{}, errors.Join(ErrRouteWrite, err)
	}
	actual, absent, err := session.runningRoute(ctx, prefix, true)
	if err != nil {
		return driver.MutationResult{}, errors.Join(ErrRouteWrite, err)
	}
	if acceptedFRRReply(reply, status) && matchesRoute(actual, absent, after) {
		return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
	}
	if status != 0 && matchesRoute(actual, absent, before) {
		return driver.MutationResult{Outcome: driver.OutcomeNotApplied}, ErrRouteWrite
	}
	return driver.MutationResult{}, ErrRouteWrite
}

func acceptedFRRReply(body []byte, status byte) bool {
	return status == 0 && strings.TrimSpace(string(body)) == ""
}

func matchesRoute(actual routeReading, absent bool, expected *staticRouteHop) bool {
	if expected == nil {
		return absent
	}
	return actual.State == intent.ObservationPresent && actual.Egress != nil &&
		actual.Gateway == expected.Gateway && *actual.Egress == expected.Egress
}
