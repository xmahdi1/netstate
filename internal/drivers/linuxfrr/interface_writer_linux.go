package linuxfrr

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/netip"
	"os/exec"
	"runtime"
	"slices"
	"strconv"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

var (
	ErrInterfaceChanged = errors.New("Linux interface does not match the reviewed precondition")
	ErrInterfaceWrite   = errors.New("Linux interface write did not return a confirmed result")
)

type interfaceEnrollment struct {
	index  int
	fields map[intent.ManagedField]bool
}

// LocalInterfaceWriter serves one enrolled target in its current namespace.
// The trusted caller supplies the authorized write scope and a check for
// management reachability and applicable reference and recovery requirements.
type LocalInterfaceWriter struct {
	opener *LocalInterfaceOpener
	scope  map[intent.ResourceID]interfaceEnrollment
	safety func(context.Context, driver.WritePrecondition) error
}

func NewLocalInterfaceWriter(ctx context.Context, opener *LocalInterfaceOpener, scope []intent.ManagedResourceFields,
	safety func(context.Context, driver.WritePrecondition) error) (*LocalInterfaceWriter, error) {
	if opener == nil || safety == nil || len(scope) == 0 {
		return nil, discovery.ErrInvalidEnrollment
	}
	if err := opener.checkRelease(ctx); err != nil {
		return nil, err
	}
	writer := &LocalInterfaceWriter{opener: opener, scope: make(map[intent.ResourceID]interfaceEnrollment), safety: safety}
	for _, entry := range scope {
		name, bound := opener.bindings[entry.Resource]
		if !bound || entry.Device != opener.target.Device || len(entry.Fields) == 0 || !interfaceName.MatchString(string(name)) {
			return nil, discovery.ErrInvalidEnrollment
		}
		if _, exists := writer.scope[entry.Resource]; exists {
			return nil, discovery.ErrInvalidEnrollment
		}
		record, err := writer.read(ctx, name, "link")
		if err != nil {
			return nil, err
		}
		fields := make(map[intent.ManagedField]bool, len(entry.Fields))
		for _, field := range entry.Fields {
			if fields[field] || (field != "adminState" && field != "mtu" && field != "ipv4") {
				return nil, discovery.ErrInvalidEnrollment
			}
			fields[field] = true
		}
		writer.scope[entry.Resource] = interfaceEnrollment{index: record.Index, fields: fields}
	}
	return writer, nil
}

func (w *LocalInterfaceWriter) Target() driver.Target {
	return driver.Target{Device: w.opener.target.Device, Capability: interfaceApply}
}

// Plan renders typed operations for this writer's enrolled apply target.
func (w *LocalInterfaceWriter) Plan(ctx context.Context, request driver.PlanRequest) ([]driver.NativeOperation, error) {
	if request.Target != w.Target() || len(request.Before) != 1 || !w.scope[request.Resource].fields[request.Before[0].Field] {
		return nil, discovery.ErrDenied
	}
	return planInterface(ctx, request)
}

func (w *LocalInterfaceWriter) CheckStep(ctx context.Context, step driver.WritePrecondition) error {
	change, err := w.prepare(step.Request)
	if err != nil {
		return err
	}
	if step.Fingerprint != w.opener.fingerprint || step.Field != change.before.Field {
		return discovery.ErrIdentityMismatch
	}
	if step.NativeIndex == 0 && !bytes.Equal(step.Baseline, change.before.Value) {
		return ErrInterfaceChanged
	}
	if err := w.safety(ctx, step); err != nil {
		return err
	}
	if err := w.opener.checkRelease(ctx); err != nil {
		return err
	}
	return w.checkBefore(ctx, change)
}

func (w *LocalInterfaceWriter) Execute(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	notApplied := driver.MutationResult{Outcome: driver.OutcomeNotApplied}
	change, err := w.prepare(request)
	if err != nil {
		return notApplied, err
	}
	// Hold the OS thread through the namespace check, the command and its
	// readback. Each invocation sends one bounded change to one interface.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := w.opener.checkRelease(ctx); err != nil {
		return notApplied, err
	}
	if err := w.checkBefore(ctx, change); err != nil {
		return notApplied, err
	}
	command := exec.CommandContext(ctx, w.opener.ipPath, change.args...)
	command.Env = []string{"LC_ALL=C"}
	var output limitedReply
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		if ctx.Err() != nil {
			return notApplied, ctx.Err()
		}
		return notApplied, ErrInterfaceWrite
	}
	commandResult := command.Wait()
	if err := ctx.Err(); err != nil {
		return driver.MutationResult{}, err
	}
	observed, err := w.current(ctx, change)
	if err != nil {
		return driver.MutationResult{}, ErrInterfaceWrite
	}
	if commandResult == nil && output.buffer.Len() == 0 && sameInterfaceValue(observed, change.after) {
		return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
	}
	var rejected *exec.ExitError
	if errors.As(commandResult, &rejected) && (rejected.ExitCode() == 1 || rejected.ExitCode() == 2) &&
		sameInterfaceValue(observed, change.before) {
		return notApplied, ErrInterfaceWrite
	}
	return driver.MutationResult{}, ErrInterfaceWrite
}

type interfaceWrite struct {
	name   intent.NativeInterface
	index  int
	object string
	args   []string
	before driver.ObservedField
	after  driver.ObservedField
}

func (w *LocalInterfaceWriter) prepare(request driver.OperationRequest) (interfaceWrite, error) {
	op := request.Operation
	if request.Target != w.Target() || len(op.Payload) > 1<<20 {
		return interfaceWrite{}, discovery.ErrDenied
	}
	enrollment, enrolled := w.scope[op.Resource]
	if !enrolled {
		return interfaceWrite{}, discovery.ErrDenied
	}
	name := w.opener.bindings[op.Resource]
	result := interfaceWrite{name: name, index: enrollment.index, object: "link"}
	switch op.Kind {
	case setInterfaceAdmin:
		var payload interfaceChange[intent.AdminState]
		if !decodeWrite(op.Payload, &payload) || !validAdmin(payload.Before) || !validAdmin(payload.After) || payload.Before == payload.After {
			return interfaceWrite{}, driver.ErrUnsupportedFeature
		}
		result.args = []string{"link", "set", "dev", string(name), string(payload.After)}
		result.before, result.after = interfaceValues(op.Resource, "adminState", payload.Before, payload.After)
	case setInterfaceMTU:
		var payload interfaceChange[uint16]
		if !decodeWrite(op.Payload, &payload) || !validMTU(payload.Before) || !validMTU(payload.After) || payload.Before == payload.After {
			return interfaceWrite{}, driver.ErrUnsupportedFeature
		}
		result.args = []string{"link", "set", "dev", string(name), "mtu", strconv.Itoa(int(payload.After))}
		result.before, result.after = interfaceValues(op.Resource, "mtu", payload.Before, payload.After)
	case addInterfaceIPv4, removeInterfaceIPv4:
		var payload interfaceAddressChange
		if !decodeWrite(op.Payload, &payload) || !validInterfaceAddresses(payload.Before) || !validInterfaceAddress(payload.Address) {
			return interfaceWrite{}, driver.ErrUnsupportedFeature
		}
		sortPrefixes(payload.Before)
		remaining := slices.Clone(payload.Before)
		verb := "add"
		if op.Kind == removeInterfaceIPv4 {
			index := slices.Index(remaining, payload.Address)
			if index < 0 || !canRemoveAddress(remaining, payload.Address) {
				return interfaceWrite{}, driver.ErrUnsupportedFeature
			}
			verb = "del"
			remaining = slices.Delete(remaining, index, index+1)
		} else {
			if slices.ContainsFunc(remaining, func(prefix netip.Prefix) bool { return prefix.Addr() == payload.Address.Addr() }) {
				return interfaceWrite{}, driver.ErrUnsupportedFeature
			}
			remaining = append(remaining, payload.Address)
			sortPrefixes(remaining)
		}
		result.object = "address"
		result.args = []string{"-4", "address", verb, payload.Address.String(), "dev", string(name)}
		result.before = addressValue(op.Resource, payload.Before)
		result.after = addressValue(op.Resource, remaining)
	default:
		return interfaceWrite{}, driver.ErrUnsupportedFeature
	}
	if !enrollment.fields[result.before.Field] {
		return interfaceWrite{}, discovery.ErrDenied
	}
	return result, nil
}

func decodeWrite(data []byte, value any) bool {
	return jsonv2.Unmarshal(data, value, jsonv2.RejectUnknownMembers(true)) == nil
}

func interfaceValues(resource intent.ResourceID, field intent.ManagedField, before, after any) (driver.ObservedField, driver.ObservedField) {
	return interfaceValue(resource, field, before), interfaceValue(resource, field, after)
}

func addressValue(resource intent.ResourceID, addresses []netip.Prefix) driver.ObservedField {
	if len(addresses) == 0 {
		return driver.ObservedField{Resource: resource, Field: "ipv4", State: intent.ObservationAbsent}
	}
	return interfaceValue(resource, "ipv4", intent.CanonicalIPv4{Addresses: addresses})
}

func interfaceValue(resource intent.ResourceID, field intent.ManagedField, value any) driver.ObservedField {
	payload, _ := json.Marshal(value) // All callers pass validated built-in types or IPv4 prefixes.
	return driver.ObservedField{Resource: resource, Field: field, State: intent.ObservationPresent, Value: payload}
}

func (w *LocalInterfaceWriter) checkBefore(ctx context.Context, change interfaceWrite) error {
	actual, err := w.current(ctx, change)
	if err != nil {
		return err
	}
	if !sameInterfaceValue(actual, change.before) {
		return ErrInterfaceChanged
	}
	return nil
}

func (w *LocalInterfaceWriter) current(ctx context.Context, change interfaceWrite) (driver.ObservedField, error) {
	record, err := w.read(ctx, change.name, change.object)
	if err != nil {
		return driver.ObservedField{}, err
	}
	if record.Index != change.index {
		return driver.ObservedField{}, discovery.ErrIdentityMismatch
	}
	return record.field(change.before.Resource, change.before.Field)
}

func (w *LocalInterfaceWriter) read(ctx context.Context, name intent.NativeInterface, object string) (interfaceReply, error) {
	output, err := w.opener.read(ctx, "-json", object, "show", "dev", string(name))
	if err != nil {
		return interfaceReply{}, err
	}
	record, err := decodeInterface(output)
	if err != nil || record.Name != string(name) {
		return interfaceReply{}, discovery.ErrInvalidObservation
	}
	return record, nil
}
