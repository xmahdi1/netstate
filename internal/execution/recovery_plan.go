package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

var (
	ErrManualRecovery = errors.New("manual recovery is required")
	ErrNoRecovery     = errors.New("the journal has no applied changes to recover")
)

type RecoveryPlanRequest struct {
	SourceRun    state.RunID
	Artifact     []byte
	Original     planner.PlanInputs
	Current      planner.PlanInputs
	Key          planner.PlanKey
	SnapshotKeys state.SnapshotKeyProvider
	CreatedAt    time.Time
	ExpiresAt    time.Time
	Evidence     map[planner.Field]planner.ChangeEvidence
	// Planners are trusted adapters capable of rendering the exact reverse
	// change for their enrolled target without making a write.
	Planners map[driver.Target]driver.Planner
}

type RecoveryPlan struct {
	Artifact planner.PlanArtifact
	Inputs   planner.PlanInputs
	Native   map[planner.Field][]driver.NativeOperation
}

// PlanRecovery builds a separately reviewed compensation for known completed
// interface updates. It uses the saved pre-change values and requires new
// snapshots after the source run. It does not open a write session.
func PlanRecovery(ctx context.Context, store *state.Store, req RecoveryPlanRequest) (RecoveryPlan, error) {
	if store == nil || req.SourceRun <= 0 || !req.ExpiresAt.After(req.CreatedAt) {
		return RecoveryPlan{}, planner.ErrInvalidPlan
	}
	journal, err := store.ExecutionJournal(ctx, req.SourceRun)
	if err != nil {
		return RecoveryPlan{}, err
	}
	if journal.FinishedAt.IsZero() || !journal.InterruptedAt.IsZero() || !journal.Prepared {
		return RecoveryPlan{}, manual("the source run needs reconciliation or has no prepared journal")
	}
	artifact, err := planner.OpenPlanArtifact(req.Artifact, planner.PlanDigest(journal.Plan))
	if err != nil {
		return RecoveryPlan{}, err
	}
	review, err := artifact.Review()
	if err != nil {
		return RecoveryPlan{}, err
	}
	if review.PreviewOnly || review.Recovery != nil || review.Binding.Mode != intent.ModeScoped ||
		req.Current.Desired.Management.Mode != intent.ModeScoped || req.Current.Desired.ID != review.Binding.Workspace {
		return RecoveryPlan{}, manual("the source and current workspace must permit scoped compensation")
	}
	if err := artifact.CheckInputs(req.Key, req.Original); err != nil {
		return RecoveryPlan{}, err
	}
	selected, err := appliedChanges(review.Changes, journal.Operations)
	if err != nil {
		return RecoveryPlan{}, err
	}
	fields := make(map[planner.Field]driver.CapabilityRequest, len(selected))
	for _, change := range selected {
		if !reversibleInterface(change) {
			return RecoveryPlan{}, manual("an applied change has no tested compensation")
		}
		fields[change.Field] = *change.Apply
	}
	original, err := recoveryObservations(ctx, store, review.Binding.Targets, fields, req.SnapshotKeys, time.Time{}, review.CreatedAt)
	if err != nil {
		return RecoveryPlan{}, err
	}
	baseline := make(map[planner.Field]json.RawMessage, len(original))
	for field, evidence := range original {
		baseline[field] = evidence.value
	}
	if err := planner.CheckReviewedChanges(req.Key, selected, baseline, req.Original.Desired); err != nil {
		return RecoveryPlan{}, err
	}
	targets, err := recoveryTargets(req.Original, req.Current, fields)
	if err != nil {
		return RecoveryPlan{}, err
	}
	current, err := recoveryObservations(ctx, store, targets, fields, req.SnapshotKeys, journal.FinishedAt, req.CreatedAt)
	if err != nil {
		return RecoveryPlan{}, err
	}
	return buildRecovery(ctx, req, artifact.ID(), targets, selected, original, current)
}

func appliedChanges(changes []planner.PlanChange, journal []state.JournalOperation) ([]planner.PlanChange, error) {
	var selected []planner.PlanChange
	next := 0
	for _, change := range changes {
		applied := 0
		for _, action := range change.Native {
			if next >= len(journal) {
				return nil, planner.ErrPlanMismatch
			}
			record := journal[next]
			if !matchesJournalOperation(record, next, change, action) {
				return nil, planner.ErrPlanMismatch
			}
			next++
			switch record.Status {
			case state.OperationApplied:
				applied++
			case state.OperationNotApplied, state.OperationSkipped:
			default:
				return nil, manual("an operation has an uncertain outcome")
			}
		}
		if applied > 0 {
			if applied != len(change.Native) {
				return nil, manual("a field was only partially applied")
			}
			selected = append(selected, change)
		}
	}
	if next != len(journal) {
		return nil, planner.ErrPlanMismatch
	}
	if len(selected) == 0 {
		return nil, ErrNoRecovery
	}
	slices.Reverse(selected)
	return selected, nil
}

func matchesJournalOperation(record state.JournalOperation, position int, change planner.PlanChange, action planner.NativeAction) bool {
	return record.Position == position && record.Device == change.Device && record.Resource == action.Resource &&
		record.Digest == state.Digest(action.PayloadDigest)
}

func reversibleInterface(change planner.PlanChange) bool {
	return change.Resource.Kind == intent.InterfaceKind && change.Kind == driver.ChangeUpdate &&
		change.ValueDigest == nil && (change.Name == "adminState" || change.Name == "mtu")
}

type recoveryObservation struct {
	value       json.RawMessage
	fingerprint string
	snapshot    int64
}

func recoveryObservations(ctx context.Context, store *state.Store, targets []planner.PlanTarget,
	fields map[planner.Field]driver.CapabilityRequest, keys state.SnapshotKeyProvider, after, through time.Time) (map[planner.Field]recoveryObservation, error) {
	result := make(map[planner.Field]recoveryObservation, len(fields))
	devices := make(map[intent.ResourceID]bool)
	for field := range fields {
		devices[field.Device] = true
	}
	for _, target := range targets {
		if !devices[target.Device] {
			continue
		}
		var fingerprint string
		for _, expected := range target.Snapshots {
			metadata, err := store.Snapshot(ctx, expected.ID)
			if err != nil {
				return nil, err
			}
			if expected.Device != target.Device || metadata.Device != expected.Device || metadata.Digest != state.Digest(expected.Digest) ||
				!metadata.CapturedAt.Equal(expected.CapturedAt) || !metadata.CapturedAt.After(after) || metadata.CapturedAt.After(through) {
				return nil, manual("a snapshot is stale or does not match the reviewed device")
			}
			observed, err := store.Observation(ctx, expected.ID, keys)
			if err != nil {
				return nil, err
			}
			if observed.Device != target.Device || observed.Fingerprint == "" || !observed.Complete || !observed.ObservedAt.Equal(metadata.CapturedAt) {
				return nil, manual("a snapshot has incomplete or unverified observations")
			}
			if fingerprint != "" && fingerprint != observed.Fingerprint {
				return nil, manual("the device observations disagree on its identity")
			}
			fingerprint = observed.Fingerprint
			for _, entry := range observed.Fields {
				field := planner.Field{Device: target.Device, Resource: entry.Resource, Name: entry.Field}
				apply, needed := fields[field]
				if !needed {
					continue
				}
				discover := apply
				discover.Operation = driver.OperationDiscover
				value, known := planner.KnownValue(field, entry)
				if _, duplicate := result[field]; duplicate || !known || observed.Capability != discover {
					return nil, manual("a changed field lacks a single verified observation")
				}
				result[field] = recoveryObservation{value: value, fingerprint: observed.Fingerprint, snapshot: expected.ID}
			}
		}
	}
	if len(result) != len(fields) {
		return nil, manual("a changed field is missing from the snapshots")
	}
	return result, nil
}

func recoveryTargets(original, current planner.PlanInputs, fields map[planner.Field]driver.CapabilityRequest) ([]planner.PlanTarget, error) {
	needed := make(map[intent.ResourceID]bool)
	for field := range fields {
		needed[field.Device] = true
	}
	var selected []planner.PlanTarget
	seen := make(map[intent.ResourceID]bool)
	for _, target := range current.Targets {
		if !needed[target.Device] {
			continue
		}
		index := slices.IndexFunc(original.Targets, func(t planner.PlanTarget) bool { return t.Device == target.Device })
		if index < 0 || seen[target.Device] {
			return nil, manual("a changed device is missing or duplicated")
		}
		old := original.Targets[index]
		if old.Driver != target.Driver || old.DriverDigest != target.DriverDigest || old.CapabilityDigest != target.CapabilityDigest ||
			!sameRecoveryDevice(target.Device, original.Desired, current.Desired) {
			return nil, manual("a changed device or its driver profile no longer matches")
		}
		selected = append(selected, target)
		seen[target.Device] = true
	}
	if len(selected) != len(needed) {
		return nil, manual("a changed device has no current observations")
	}
	return selected, nil
}

func sameRecoveryDevice(id intent.ResourceID, original, current intent.CanonicalWorkspace) bool {
	match := func(device intent.CanonicalDevice) bool { return device.ID == id }
	first, second := slices.IndexFunc(original.Devices, match), slices.IndexFunc(current.Devices, match)
	return first >= 0 && second >= 0 && reflect.DeepEqual(original.Devices[first], current.Devices[second])
}

func buildRecovery(ctx context.Context, req RecoveryPlanRequest, source planner.PlanDigest, targets []planner.PlanTarget,
	selected []planner.PlanChange, before, current map[planner.Field]recoveryObservation) (RecoveryPlan, error) {
	inputs := req.Current
	inputs.Targets = targets
	inputs.Desired.Interfaces = slices.Clone(inputs.Desired.Interfaces)
	native := make(map[planner.Field][]driver.NativeOperation, len(selected))
	capabilities := make(map[planner.Field]driver.CapabilityRequest, len(selected))
	var changes []planner.Change
	var sequence []planner.Dependency
	for _, change := range selected {
		field := change.Field
		old, fresh := before[field], current[field]
		if old.fingerprint != fresh.fingerprint || !bytes.Equal(old.value, change.Before) || !bytes.Equal(fresh.value, change.After) {
			return RecoveryPlan{}, manual("current state does not match the recorded change")
		}
		if !restoreInterface(field, old.value, req.Original.Desired, &inputs.Desired) {
			return RecoveryPlan{}, manual("the original interface setting cannot be restored")
		}
		inverse := planner.Change{Field: field, Kind: driver.ChangeUpdate, Before: fresh.value, After: old.value}
		if len(changes) != 0 {
			sequence = append(sequence, planner.Dependency{Prerequisite: changes[len(changes)-1].Field, Dependent: field})
		}
		changes = append(changes, inverse)
		capabilities[field] = *change.Apply
	}
	schedule, err := planner.ScheduleChanges(planner.ScheduleRequest{Diff: planner.DiffResult{Changes: changes},
		Dependencies: sequence, Evidence: req.Evidence})
	if err != nil || len(schedule.Blockers) != 0 {
		return RecoveryPlan{}, manual("the inverse changes could not be safely ordered")
	}
	for _, inverse := range schedule.Changes {
		target := driver.Target{Device: inverse.Device, Capability: capabilities[inverse.Field]}
		adapter := req.Planners[target]
		if adapter == nil {
			return RecoveryPlan{}, manual("the exact device profile has no compensation planner")
		}
		observed := func(value json.RawMessage) []driver.ObservedField {
			return []driver.ObservedField{{Resource: inverse.Resource, Field: inverse.Name, State: intent.ObservationPresent,
				Value: bytes.Clone(value)}}
		}
		operations, err := adapter.Plan(ctx, driver.PlanRequest{Target: target, Resource: inverse.Resource, Change: inverse.Kind,
			Before: observed(inverse.Before), After: observed(inverse.After)})
		if err != nil || len(operations) == 0 {
			if ctx.Err() != nil {
				return RecoveryPlan{}, ctx.Err()
			}
			return RecoveryPlan{}, manual("the device cannot render a supported inverse")
		}
		native[inverse.Field] = operations
	}
	artifact, err := planner.NewRecoveryArtifact(req.Key, planner.PlanRequest{Inputs: inputs, CreatedAt: req.CreatedAt,
		ExpiresAt: req.ExpiresAt, Schedule: schedule, Native: native}, capabilities,
		planner.RecoveryBinding{Run: req.SourceRun, Plan: source})
	if err != nil {
		return RecoveryPlan{}, err
	}
	return RecoveryPlan{Artifact: artifact, Inputs: inputs, Native: native}, nil
}

func restoreInterface(field planner.Field, value json.RawMessage, original intent.CanonicalWorkspace, desired *intent.CanonicalWorkspace) bool {
	match := func(link intent.CanonicalInterface) bool {
		return link.Target.Device == field.Device && link.Target.Interface.Name == field.Resource.Name
	}
	before, index := slices.IndexFunc(original.Interfaces, match), slices.IndexFunc(desired.Interfaces, match)
	if before < 0 || index < 0 || original.Interfaces[before].Target != desired.Interfaces[index].Target {
		return false
	}
	link := &desired.Interfaces[index]
	switch field.Name {
	case "adminState":
		return json.Unmarshal(value, &link.AdminState) == nil
	case "mtu":
		return json.Unmarshal(value, &link.MTU) == nil
	default:
		return false
	}
}

func manual(reason string) error { return fmt.Errorf("%w: %s", ErrManualRecovery, reason) }
