package srlinux

import (
	"context"
	"errors"
	"net/netip"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/transport"
)

var (
	ErrWritePrecondition = errors.New("SR Linux configuration does not match the reviewed change")
	ErrWriteReadback     = errors.New("SR Linux did not confirm the requested configuration")
)

type writeSession struct {
	verifier *transport.Verifier
	device   intent.ResourceID
	auth     transport.GNMIWriteAuthentication
}

func (s writeSession) apply(ctx context.Context, request *gnmi.SetRequest, verify func(gnmiGetter, bool) error) (driver.MutationResult, error) {
	rejected := driver.MutationResult{Outcome: driver.OutcomeNotApplied}
	reader, err := openVerifiedLab(ctx, s.verifier, s.device, s.auth.ReadAccount)
	if err != nil {
		return rejected, err
	}
	defer reader.Close()
	if err := verify(reader, false); err != nil {
		return rejected, err
	}
	scope := make([]transport.GNMIWriteScope, 0, len(request.Delete)+len(request.Update))
	for _, path := range request.Delete {
		scope = append(scope, transport.GNMIWriteScope{Path: path, Delete: true})
	}
	for _, update := range request.Update {
		scope = append(scope, transport.GNMIWriteScope{Path: update.Path, Update: true})
	}
	writer, err := s.verifier.OpenGNMIWriter(ctx, s.device, s.auth, scope)
	if err != nil {
		return rejected, err
	}
	defer writer.Close()
	if err := writer.Set(ctx, request); err != nil {
		if errors.Is(err, transport.ErrGNMISetRejected) && verify(reader, false) == nil {
			return rejected, err
		}
		return driver.MutationResult{}, err
	}
	if err := verify(reader, true); err != nil {
		return driver.MutationResult{}, ErrWriteReadback
	}
	return driver.MutationResult{Outcome: driver.OutcomeApplied}, nil
}

func validWriteAccount(reader transport.GNMIAuthentication, writer transport.GNMIWriteAuthentication) bool {
	return writer.ReadAccount == reader && writer.User != "" && writer.User != reader.User &&
		writer.CredentialRef != reader.CredentialRef && writer.CredentialRef.Validate() == nil
}

func writeCapability(read driver.CapabilityRequest) driver.CapabilityRequest {
	read.Operation = driver.OperationApply
	return read
}

func updateJSON(value []byte, path ...*gnmi.PathElem) *gnmi.Update {
	return &gnmi.Update{Path: &gnmi.Path{Elem: path},
		Val: &gnmi.TypedValue{Value: &gnmi.TypedValue_JsonIetfVal{JsonIetfVal: value}}}
}

func validIPv4Host(prefix netip.Prefix) bool {
	address := prefix.Addr()
	return prefix.IsValid() && address.Is4() && !address.IsUnspecified() && !address.IsMulticast() &&
		address != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}
