package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

var ErrAdoptionScope = errors.New("declare scoped management.adopt fields for the device in the selected snapshot")

const adoptionSnapshotMaxAge = 15 * time.Minute

type AdoptRequest struct {
	Manifest   string
	StateDir   string
	KeyFile    string
	SnapshotID int64
	Approval   planner.PlanDigest
}

type AdoptionView struct {
	APIVersion string             `json:"apiVersion"`
	ID         planner.PlanDigest `json:"id"`
	Snapshot   SnapshotView       `json:"snapshot"`
	Adopted    bool               `json:"adopted"`
}

// Adopt reviews explicitly requested ownership for the device in one saved
// snapshot. An exact approval changes only workspace ownership records.
func (s Service) Adopt(ctx context.Context, req AdoptRequest, now time.Time) (AdoptionView, error) {
	if req.SnapshotID <= 0 || now.IsZero() {
		return AdoptionView{}, state.ErrInvalidRecord
	}
	registry, err := builtInDrivers()
	if err != nil {
		return AdoptionView{}, err
	}
	desired, err := intent.LoadCanonicalWorkspace(req.Manifest, registry.ExtensionSchemas()...)
	if err != nil {
		return AdoptionView{}, err
	}
	if desired.Management.Mode != intent.ModeScoped || len(desired.Management.Adopt) == 0 {
		return AdoptionView{}, ErrAdoptionScope
	}
	open := state.OpenReadOnly
	if req.Approval != (planner.PlanDigest{}) {
		open = state.OpenExisting
	}
	store, err := open(ctx, req.StateDir, desired.ID.Name)
	if err != nil {
		return AdoptionView{}, err
	}
	defer store.Close()
	keys := state.FileSnapshotKeys(req.KeyFile)
	observation, err := store.Observation(ctx, req.SnapshotID, keys)
	if err != nil {
		return AdoptionView{}, err
	}
	if observation.ObservedAt.After(now) || !now.Before(observation.ObservedAt.Add(adoptionSnapshotMaxAge)) {
		return AdoptionView{}, fmt.Errorf("%w: run discover again before adopting fields", ErrStaleObservation)
	}
	var scope []intent.ManagedResourceFields
	for _, entry := range desired.Management.Adopt {
		if entry.Device == observation.Device {
			scope = append(scope, entry)
		}
	}
	if len(scope) == 0 {
		return AdoptionView{}, ErrAdoptionScope
	}
	device := slices.IndexFunc(desired.Devices, func(device intent.CanonicalDevice) bool { return device.ID == observation.Device })
	if device < 0 {
		return AdoptionView{}, ErrAdoptionScope
	}
	implementation, err := registry.Lookup(desired.Devices[device].Driver)
	if err != nil || observation.Capability.Mode != intent.ModeScoped || implementation.Capabilities().Require(observation.Capability) != nil {
		return AdoptionView{}, fmt.Errorf("%w: the snapshot does not match the device driver", ErrStaleObservation)
	}
	plan, err := store.ProposeAdoption(ctx, req.SnapshotID, scope, keys)
	if err != nil {
		return AdoptionView{}, err
	}
	snapshot := snapshotView(req.SnapshotID, observation)
	selected := make(map[planner.Field]bool)
	for _, entry := range plan.Scope {
		for _, name := range entry.Fields {
			selected[planner.Field{Device: entry.Device, Resource: entry.Resource, Name: name}] = true
		}
	}
	var fields []planner.ObservedFieldReview
	for _, field := range snapshot.Fields {
		if selected[field.Field] {
			if field.State != "present" {
				return AdoptionView{}, state.ErrUnobservedField
			}
			fields = append(fields, field)
		}
	}
	snapshot.Fields, snapshot.Complete = fields, true
	view := AdoptionView{APIVersion: "netstate.io/adoption/v1alpha1", ID: planner.PlanDigest(plan.Digest), Snapshot: snapshot}
	if req.Approval == (planner.PlanDigest{}) {
		return view, nil
	}
	if req.Approval != view.ID {
		return AdoptionView{}, state.ErrInvalidApproval
	}
	if _, err := store.UnfinishedExecution(ctx); err == nil {
		return AdoptionView{}, state.ErrExecutionLocked
	} else if !errors.Is(err, state.ErrNotFound) {
		return AdoptionView{}, err
	}
	approval := state.AdoptionApproval{PlanDigest: plan.Digest, ApprovedBy: fmt.Sprintf("uid:%d", os.Geteuid()), ApprovedAt: now}
	if err := store.Adopt(ctx, plan, approval, keys); err != nil {
		return AdoptionView{}, err
	}
	view.Adopted = true
	return view, nil
}
