package planner

import (
	"context"
	"errors"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

var ErrFullReplacementUncertified = errors.New("full-device replacement requires separate capability and recovery certification")

// DiffAuthoritative previews changes in an explicit field boundary. Every
// boundary field must have a qualified, known observation before any change
// is returned.
func DiffAuthoritative(ctx context.Context, registry driver.Registry, store *state.Store, keys state.SnapshotKeyProvider, request DiffRequest) (DiffResult, error) {
	if request.Desired.Management.Mode != intent.ModeAuthoritative {
		return DiffResult{}, ErrUnsupportedPolicy
	}
	if len(request.Desired.Management.Boundaries) == 0 {
		return DiffResult{}, ErrInvalidScope
	}
	drivers := make(map[intent.ResourceID]intent.DriverRef, len(request.Desired.Devices))
	for _, device := range request.Desired.Devices {
		drivers[device.ID] = device.Driver
	}
	certified := func(device intent.ResourceID, capability driver.CapabilityRequest) bool {
		implementation, err := registry.Lookup(drivers[device])
		return err == nil && implementation.Capabilities().Require(capability) == nil
	}
	return diff(ctx, store, keys, request, certified)
}

// FullReplacementRequest represents whole-device replacement independently of
// a field boundary or prune policy.
type FullReplacementRequest struct {
	Device intent.ResourceID
}

// DiffFullReplacement fails closed while no driver has separate qualification
// for whole-device replacement and recovery.
func DiffFullReplacement(ctx context.Context, request FullReplacementRequest) (DiffResult, error) {
	if err := ctx.Err(); err != nil {
		return DiffResult{}, err
	}
	if !request.Device.Workspace.Valid() || !validResource(request.Device, request.Device.Workspace, intent.DeviceKind) {
		return DiffResult{}, ErrInvalidScope
	}
	return DiffResult{}, ErrFullReplacementUncertified
}
