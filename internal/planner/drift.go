package planner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

type DriftClass string

const (
	DriftUnmanaged DriftClass = "unmanaged"
	DriftInSync    DriftClass = "in_sync"
	DriftDesired   DriftClass = "desired_change"
	DriftExternal  DriftClass = "external_drift"
	DriftUnknown   DriftClass = "unknown"
	DriftConflict  DriftClass = "ownership_conflict"
)

type DriftField struct {
	Field
	Class         DriftClass      `json:"class"`
	Owned         bool            `json:"owned"`
	ObservedState string          `json:"observedState"`
	Observed      json.RawMessage `json:"observed,omitempty"`
	Desired       json.RawMessage `json:"desired,omitempty"`
	Reason        BlockerCode     `json:"reason,omitempty"`
	Redacted      bool            `json:"redacted,omitempty"`
}

// ClassifyDrift compares saved observations with desired intent and the last
// approved ownership baseline. With no baseline it makes no claim of drift.
func ClassifyDrift(ctx context.Context, store *state.Store, keys state.SnapshotKeyProvider, request DiffRequest, observedFields []Field) ([]DriftField, error) {
	if store == nil {
		return nil, ErrInvalidScope
	}
	fields, err := requestedFields(request)
	if err != nil {
		return nil, err
	}
	known := make(map[Field]bool, len(fields)+len(observedFields))
	for _, field := range fields {
		known[field.Field] = true
	}
	index := indexDesired(request.Desired)
	for _, field := range observedFields {
		if known[field] {
			continue
		}
		known[field] = true
		value, _ := index.normalized(field)
		fields = append(fields, requestField{Field: field, desired: value})
	}
	slices.SortFunc(fields, func(a, b requestField) int { return compareField(a.Field, b.Field) })

	mode := request.Desired.Management.Mode
	observed, invalid, err := readObservations(ctx, store, keys, request.SnapshotIDs, fields, mode, nil)
	if err != nil {
		return nil, err
	}
	baselines := baselineReader{store: store, keys: keys, cache: make(map[int64]driver.Observation)}
	result := make([]DriftField, 0, len(fields))
	for _, field := range fields {
		difference, err := classifyDriftField(ctx, baselines, field, observed[field.Field], invalid[field.Field], mode)
		if err != nil {
			return nil, err
		}
		if privateReviewField(field.Name) {
			difference.Redacted = len(difference.Observed) != 0 || len(difference.Desired) != 0
			difference.Observed, difference.Desired = nil, nil
		}
		result = append(result, difference)
	}
	return result, nil
}

func classifyDriftField(ctx context.Context, baselines baselineReader, field requestField, observation observationField,
	invalid BlockerCode, mode intent.ManagementMode) (DriftField, error) {
	entry := DriftField{Field: field.Field, Desired: field.desired, Class: DriftUnknown, ObservedState: "unknown"}
	claim, err := baselines.store.Ownership(ctx, field.Device, field.Resource, field.Name)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return DriftField{}, err
	}
	entry.Owned = err == nil
	switch {
	case invalid != "":
		entry.Reason = invalid
		return entry, nil
	case observation.value.State == intent.ObservationUnknown:
		entry.Reason = ObservationUnknown
		return entry, nil
	case observation.value.State == intent.ObservationPresent:
		value, ok := normalizeValue(field.Field, observation.value.Value)
		if !ok {
			entry.Reason = InvalidObservation
			return entry, nil
		}
		entry.Observed, entry.ObservedState = value, "present"
	default:
		entry.ObservedState = "absent"
	}
	if !entry.Owned {
		entry.Class = DriftUnmanaged
		return entry, nil
	}
	last, reason, err := baselines.lastApplied(ctx, claim, observation.fingerprint, mode)
	if errors.Is(err, state.ErrNotFound) {
		reason, err = BaselineMissing, nil
	}
	if err != nil {
		return DriftField{}, err
	}
	switch {
	case reason != "":
		entry.Class, entry.Reason = DriftConflict, reason
	case !bytes.Equal(last, entry.Observed):
		entry.Class, entry.Reason = DriftExternal, ExternalDrift
	case (field.desired != nil || field.remove) && !bytes.Equal(field.desired, entry.Observed):
		entry.Class = DriftDesired
	default:
		entry.Class = DriftInSync
	}
	return entry, nil
}
