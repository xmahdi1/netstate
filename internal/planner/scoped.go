// Package planner compares desired intent with saved observations.
package planner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

var (
	ErrInvalidScope      = errors.New("invalid diff scope")
	ErrUnsupportedPolicy = errors.New("management mode or deletion policy is unsupported by this diff")
)

type DiffRequest struct {
	Desired     intent.CanonicalWorkspace
	SnapshotIDs []int64
	Delete      []intent.ManagedResourceFields
}

type ScopedRequest = DiffRequest

type Field struct {
	Device   intent.ResourceID   `json:"device"`
	Resource intent.ResourceID   `json:"resource"`
	Name     intent.ManagedField `json:"field"`
}

type Change struct {
	Field
	Kind   driver.ChangeKind `json:"kind"`
	Before json.RawMessage   `json:"before,omitempty"`
	After  json.RawMessage   `json:"after,omitempty"`
}

type BlockerCode string

const (
	ObservationUnknown   BlockerCode = "observation_unknown"
	InvalidObservation   BlockerCode = "invalid_observation"
	IdentityMismatch     BlockerCode = "identity_mismatch"
	OwnershipRequired    BlockerCode = "ownership_required"
	BaselineMissing      BlockerCode = "baseline_missing"
	ExternalDrift        BlockerCode = "external_drift"
	UnverifiedCapability BlockerCode = "unverified_capability"
)

type Blocker struct {
	Field
	Code BlockerCode `json:"code"`
}

type DiffResult struct {
	Changes  []Change  `json:"changes"`
	Blockers []Blocker `json:"blockers"`
}

type ScopedResult = DiffResult

type requestField struct {
	Field
	desired json.RawMessage
	remove  bool
}

type observationField struct {
	value       driver.ObservedField
	fingerprint string
}

// DiffScoped returns field changes from saved discovery. A blocked result
// carries diagnostics and no changes. The diff never modifies workspace state.
func DiffScoped(ctx context.Context, store *state.Store, keys state.SnapshotKeyProvider, request ScopedRequest) (ScopedResult, error) {
	if request.Desired.Management.Mode != intent.ModeScoped {
		return ScopedResult{}, ErrUnsupportedPolicy
	}
	return diff(ctx, store, keys, request, nil)
}

type capabilityCheck func(intent.ResourceID, driver.CapabilityRequest) bool

func diff(ctx context.Context, store *state.Store, keys state.SnapshotKeyProvider, request DiffRequest, certified capabilityCheck) (DiffResult, error) {
	if err := ctx.Err(); err != nil {
		return DiffResult{}, err
	}
	if store == nil {
		return DiffResult{}, ErrInvalidScope
	}
	fields, err := requestedFields(request)
	if err != nil {
		return DiffResult{}, err
	}
	result := DiffResult{Changes: []Change{}, Blockers: []Blocker{}}
	if len(fields) == 0 {
		return result, nil
	}
	mode := request.Desired.Management.Mode
	observed, invalid, err := readObservations(ctx, store, keys, request.SnapshotIDs, fields, mode, certified)
	if err != nil {
		return DiffResult{}, err
	}
	baselines := baselineReader{store: store, keys: keys, cache: make(map[int64]driver.Observation)}
	for _, field := range fields {
		if code := invalid[field.Field]; code != "" {
			result.Blockers = append(result.Blockers, Blocker{Field: field.Field, Code: code})
			continue
		}
		change, blocker, err := diffField(ctx, baselines, field, observed[field.Field], mode)
		if err != nil {
			return DiffResult{}, err
		}
		if blocker != "" {
			result.Blockers = append(result.Blockers, Blocker{Field: field.Field, Code: blocker})
		} else if change.Kind != "" {
			result.Changes = append(result.Changes, change)
		}
	}
	if len(result.Blockers) != 0 {
		result.Changes = result.Changes[:0]
	}
	return result, nil
}

func diffField(ctx context.Context, baselines baselineReader, field requestField, observed observationField, mode intent.ManagementMode) (Change, BlockerCode, error) {
	if observed.value.State == intent.ObservationUnknown {
		return Change{}, ObservationUnknown, nil
	}
	var current json.RawMessage
	if observed.value.State == intent.ObservationPresent {
		var ok bool
		current, ok = normalizeValue(field.Field, observed.value.Value)
		if !ok {
			return Change{}, InvalidObservation, nil
		}
	}
	if (field.desired == nil && !field.remove) || bytes.Equal(field.desired, current) {
		return Change{}, "", nil
	}
	claim, err := baselines.store.Ownership(ctx, field.Device, field.Resource, field.Name)
	switch {
	case errors.Is(err, state.ErrNotFound):
		if mode == intent.ModeScoped && current != nil {
			return Change{}, OwnershipRequired, nil
		}
	case err != nil:
		return Change{}, "", err
	default:
		last, code, err := baselines.lastApplied(ctx, claim, observed.fingerprint, mode)
		if err != nil || code != "" {
			return Change{}, code, err
		}
		if !bytes.Equal(last, current) {
			return Change{}, ExternalDrift, nil
		}
	}
	kind := driver.ChangeUpdate
	switch {
	case current == nil:
		kind = driver.ChangeCreate
	case field.desired == nil:
		kind = driver.ChangeDelete
	}
	return Change{Field: field.Field, Kind: kind, Before: current, After: field.desired}, "", nil
}

type baselineReader struct {
	store *state.Store
	keys  state.SnapshotKeyProvider
	cache map[int64]driver.Observation
}

func (r baselineReader) lastApplied(ctx context.Context, claim state.Ownership, fingerprint string, mode intent.ManagementMode) (json.RawMessage, BlockerCode, error) {
	id, err := r.store.VerifiedBaseline(ctx, claim)
	if errors.Is(err, state.ErrNotFound) {
		if claim.Adoption == (state.Digest{}) {
			return nil, BaselineMissing, nil
		}
		audit, err := r.store.Adoption(ctx, claim.Adoption)
		if err != nil {
			return nil, "", err
		}
		if !slices.ContainsFunc(audit.Plan.Scope, func(scope intent.ManagedResourceFields) bool {
			return scope.Device == claim.Device && scope.Resource == claim.Resource && slices.Contains(scope.Fields, claim.Field)
		}) {
			return nil, BaselineMissing, nil
		}
		id = audit.Plan.SnapshotID
	} else if err != nil {
		return nil, "", err
	}
	baseline, ok := r.cache[id]
	if !ok {
		baseline, err = r.store.Observation(ctx, id, r.keys)
		if err != nil {
			return nil, "", err
		}
		r.cache[id] = baseline
	}
	if baseline.Device != claim.Device || baseline.Fingerprint != fingerprint {
		return nil, IdentityMismatch, nil
	}
	if (baseline.Capability.Mode != intent.ModeScoped && baseline.Capability.Mode != mode) ||
		baseline.Capability.Feature != observationFeature(claim.Resource.Kind) {
		return nil, BaselineMissing, nil
	}
	for _, field := range baseline.Fields {
		if field.Resource == claim.Resource && field.Field == claim.Field && field.State == intent.ObservationPresent {
			value, ok := normalizeValue(Field{Device: claim.Device, Resource: claim.Resource, Name: claim.Field}, field.Value)
			if ok {
				return value, "", nil
			}
		}
	}
	return nil, BaselineMissing, nil
}

func readObservations(ctx context.Context, store *state.Store, keys state.SnapshotKeyProvider, ids []int64, fields []requestField,
	mode intent.ManagementMode, certified capabilityCheck) (map[Field]observationField, map[Field]BlockerCode, error) {
	requested := make(map[Field]bool, len(fields))
	for _, field := range fields {
		requested[field.Field] = true
	}
	values := make(map[Field]observationField)
	invalid := make(map[Field]BlockerCode)
	fingerprints := make(map[intent.ResourceID]string)
	mismatched := make(map[intent.ResourceID]bool)
	for _, id := range ids {
		observation, err := store.Observation(ctx, id, keys)
		if err != nil {
			return nil, nil, err
		}
		verified := certified == nil || certified(observation.Device, observation.Capability)
		for _, field := range observation.Fields {
			key := Field{Device: observation.Device, Resource: field.Resource, Name: field.Field}
			if !requested[key] {
				continue
			}
			if previous := fingerprints[observation.Device]; previous != "" && previous != observation.Fingerprint {
				mismatched[observation.Device] = true
			}
			fingerprints[observation.Device] = observation.Fingerprint
			if _, duplicate := values[key]; duplicate || observation.Capability.Mode != mode ||
				observation.Capability.Feature != observationFeature(field.Resource.Kind) {
				invalid[key] = InvalidObservation
			} else if !verified {
				invalid[key] = UnverifiedCapability
			}
			values[key] = observationField{value: field, fingerprint: observation.Fingerprint}
		}
	}
	for _, field := range fields {
		if mismatched[field.Device] {
			invalid[field.Field] = IdentityMismatch
		}
	}
	return values, invalid, nil
}

func observationFeature(kind intent.Kind) driver.Feature {
	switch kind {
	case intent.InterfaceKind:
		return driver.FeatureInterface
	case intent.SegmentKind:
		return driver.FeatureVLAN
	case intent.StaticRouteKind:
		return driver.FeatureStaticRoute
	default:
		return ""
	}
}

func compareField(a, b Field) int {
	return cmp.Or(compareResource(a.Device, b.Device), compareResource(a.Resource, b.Resource), cmp.Compare(a.Name, b.Name))
}

func compareResource(a, b intent.ResourceID) int {
	return cmp.Or(cmp.Compare(a.Workspace, b.Workspace), cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Name, b.Name))
}
