package srlinux

import (
	"bytes"
	"cmp"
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

const (
	writeInterfaceAdmin = "update-admin-state"
	writeInterfaceIPv4  = "change-static-ipv4"
)

type interfaceAdminChange struct {
	Before intent.AdminState `json:"before"`
	After  intent.AdminState `json:"after"`
}

type interfaceIPv4Change struct {
	Before []netip.Prefix `json:"before"`
	After  []netip.Prefix `json:"after"`
}

// InterfaceWriter changes enrolled fields on already configured ports.
// The caller binds whole-field approval and management-path checks. IPv4
// writes require an independently verified, unfiltered configuration view.
type InterfaceWriter struct {
	opener       *InterfaceOpener
	writer       writeSession
	scope        map[intent.ResourceID]map[intent.ManagedField]bool
	completeView bool
}

func NewInterfaceWriter(opener *InterfaceOpener, auth transport.GNMIWriteAuthentication,
	scope []intent.ManagedResourceFields, completeView bool) (*InterfaceWriter, error) {
	if opener == nil || !validWriteAccount(opener.auth, auth) || len(scope) == 0 {
		return nil, discovery.ErrInvalidEnrollment
	}
	w := &InterfaceWriter{opener: opener, completeView: completeView,
		writer: writeSession{verifier: opener.verifier, device: opener.target.Device, auth: auth},
		scope:  make(map[intent.ResourceID]map[intent.ManagedField]bool)}
	for _, entry := range scope {
		if opener.ports[entry.Resource] == "" || entry.Device != opener.target.Device || w.scope[entry.Resource] != nil || len(entry.Fields) == 0 {
			return nil, discovery.ErrInvalidEnrollment
		}
		fields := make(map[intent.ManagedField]bool)
		for _, field := range entry.Fields {
			if fields[field] || (field != "adminState" && (field != "ipv4" || !completeView)) {
				return nil, discovery.ErrInvalidEnrollment
			}
			fields[field] = true
		}
		w.scope[entry.Resource] = fields
	}
	return w, nil
}

func (w *InterfaceWriter) Target() driver.Target {
	return driver.Target{Device: w.opener.target.Device, Capability: writeCapability(interfaceDiscovery)}
}

func (w *InterfaceWriter) Plan(ctx context.Context, request driver.PlanRequest) ([]driver.NativeOperation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if request.Target != w.Target() || len(request.Before) != 1 || len(request.After) != 1 {
		return nil, discovery.ErrDenied
	}
	before, after := request.Before[0], request.After[0]
	if before.Resource != request.Resource || after.Resource != request.Resource || before.Field != after.Field ||
		!w.scope[request.Resource][before.Field] {
		return nil, discovery.ErrDenied
	}
	switch before.Field {
	case "adminState":
		var change interfaceAdminChange
		if request.Change != driver.ChangeUpdate || before.State != intent.ObservationPresent || after.State != intent.ObservationPresent ||
			!decodeWriteValue(before.Value, &change.Before) || !decodeWriteValue(after.Value, &change.After) || !change.valid() {
			return nil, driver.ErrUnsupportedFeature
		}
		return encodeWrite(request.Resource, writeInterfaceAdmin, change)
	case "ipv4":
		var change interfaceIPv4Change
		var ok bool
		change.Before, ok = addressField(before)
		if !ok {
			return nil, driver.ErrUnsupportedFeature
		}
		change.After, ok = addressField(after)
		if !ok || !change.valid() || change.kind() != request.Change {
			return nil, driver.ErrUnsupportedFeature
		}
		return encodeWrite(request.Resource, writeInterfaceIPv4, change)
	default:
		return nil, discovery.ErrDenied
	}
}

func (w *InterfaceWriter) Execute(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	rejected := driver.MutationResult{Outcome: driver.OutcomeNotApplied}
	if request.Target != w.Target() || len(request.Operation.Payload) > 1<<20 {
		return rejected, discovery.ErrDenied
	}
	op := request.Operation
	port := w.opener.ports[op.Resource]
	fields := w.scope[op.Resource]
	link := keyedElem(interfaceNode, "name", port)
	switch op.Kind {
	case writeInterfaceAdmin:
		var change interfaceAdminChange
		if !fields["adminState"] || !decodeWriteValue(op.Payload, &change) || !change.valid() {
			return rejected, driver.ErrUnsupportedFeature
		}
		native := func(state intent.AdminState) string {
			if state == intent.AdminUp {
				return "enable"
			}
			return "disable"
		}
		path := []*gnmi.PathElem{link, pathElem("admin-state")}
		value, _ := json.Marshal(native(change.After))
		return w.writer.apply(ctx, &gnmi.SetRequest{Update: []*gnmi.Update{updateJSON(value, path...)}},
			func(reader gnmiGetter, after bool) error {
				want := change.Before
				if after {
					want = change.After
				}
				actual, err := readString(ctx, reader, gnmi.GetRequest_CONFIG, path...)
				if err != nil {
					return err
				}
				if actual == nil || *actual != native(want) {
					return ErrWritePrecondition
				}
				return nil
			})
	case writeInterfaceIPv4:
		var change interfaceIPv4Change
		if !fields["ipv4"] || !decodeWriteValue(op.Payload, &change) || !change.valid() {
			return rejected, driver.ErrUnsupportedFeature
		}
		return w.writeAddresses(ctx, port, change)
	default:
		return rejected, driver.ErrUnsupportedFeature
	}
}

func (w *InterfaceWriter) writeAddresses(ctx context.Context, port string, change interfaceIPv4Change) (driver.MutationResult, error) {
	path := func(prefix netip.Prefix) []*gnmi.PathElem {
		return []*gnmi.PathElem{keyedElem(interfaceNode, "name", port), keyedElem("subinterface", "index", "0"),
			pathElem("ipv4"), keyedElem("address", "ip-prefix", prefix.String())}
	}
	request := &gnmi.SetRequest{}
	for _, prefix := range change.Before {
		if !slices.Contains(change.After, prefix) {
			request.Delete = append(request.Delete, &gnmi.Path{Elem: path(prefix)})
		}
	}
	for _, prefix := range change.After {
		if !slices.Contains(change.Before, prefix) {
			data, _ := json.Marshal(map[string]string{"ip-prefix": prefix.String()})
			request.Update = append(request.Update, updateJSON(data, path(prefix)...))
		}
	}
	return w.writer.apply(ctx, request, func(reader gnmiGetter, after bool) error {
		want := change.Before
		if after {
			want = change.After
		}
		addresses, err := readWriteAddresses(ctx, reader, port, w.completeView)
		if err != nil {
			return err
		}
		if addresses == nil || !slices.Equal(addresses, want) {
			return ErrWritePrecondition
		}
		return nil
	})
}

func readWriteAddresses(ctx context.Context, reader gnmiGetter, port string, completeView bool) ([]netip.Prefix, error) {
	raw, err := readInterfaceIPv4(ctx, reader, port)
	if err != nil {
		return nil, err
	}
	addresses, err := decodeIPv4(raw)
	if err != nil || addresses != nil || !completeView || len(raw) == 0 {
		return addresses, err
	}
	var object map[string]json.RawMessage
	if err := jsonv2.Unmarshal(raw, &object); err != nil {
		return nil, discovery.ErrInvalidObservation
	}
	if bytes.Equal(object["admin-state"], []byte(`"enable"`)) && object["address"] == nil && object["dhcp-client"] == nil {
		return []netip.Prefix{}, nil
	}
	return nil, nil
}

func (c interfaceAdminChange) valid() bool {
	valid := func(state intent.AdminState) bool { return state == intent.AdminUp || state == intent.AdminDown }
	return valid(c.Before) && valid(c.After) && c.Before != c.After
}

func (c *interfaceIPv4Change) valid() bool {
	return sortWritePrefixes(c.Before) && sortWritePrefixes(c.After) && !slices.Equal(c.Before, c.After)
}

func (c interfaceIPv4Change) kind() driver.ChangeKind {
	switch {
	case len(c.Before) == 0:
		return driver.ChangeCreate
	case len(c.After) == 0:
		return driver.ChangeDelete
	default:
		return driver.ChangeUpdate
	}
}

func addressField(field driver.ObservedField) ([]netip.Prefix, bool) {
	if field.State == intent.ObservationAbsent && len(field.Value) == 0 {
		return nil, true
	}
	var value intent.CanonicalIPv4
	if field.State != intent.ObservationPresent || !decodeWriteValue(field.Value, &value) ||
		value.RoutingContext != nil || len(value.Addresses) == 0 {
		return nil, false
	}
	return value.Addresses, sortWritePrefixes(value.Addresses)
}

func sortWritePrefixes(addresses []netip.Prefix) bool {
	slices.SortFunc(addresses, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	})
	for i, prefix := range addresses {
		if !validIPv4Host(prefix) || prefix.Bits() == 32 || (i > 0 && addresses[i-1].Addr() == prefix.Addr()) {
			return false
		}
	}
	return true
}

func encodeWrite(id intent.ResourceID, kind string, change any) ([]driver.NativeOperation, error) {
	payload, err := json.Marshal(change)
	if err != nil {
		return nil, err
	}
	return []driver.NativeOperation{{Resource: id, Kind: kind, Payload: payload}}, nil
}

func decodeWriteValue(data []byte, value any) bool {
	return jsonv2.Unmarshal(data, value, jsonv2.RejectUnknownMembers(true)) == nil
}
