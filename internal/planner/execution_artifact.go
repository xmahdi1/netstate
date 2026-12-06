package planner

import (
	"bytes"
	"encoding/json"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

// NewExecutionArtifact records an online schedule with an exact write profile
// and native payload commitments for every change. It carries no authorization.
func NewExecutionArtifact(key PlanKey, request PlanRequest, apply map[Field]driver.CapabilityRequest) (PlanArtifact, error) {
	if len(apply) == 0 || len(apply) != len(request.Schedule.Changes) {
		return PlanArtifact{}, ErrInvalidPlan
	}
	return newPlanArtifact(key, request, apply, nil)
}

// RecoveryBinding identifies the original execution and its exact artifact.
type RecoveryBinding struct {
	Run  state.RunID `json:"run"`
	Plan PlanDigest  `json:"plan"`
}

// NewRecoveryArtifact builds a separate execution artifact for compensation.
func NewRecoveryArtifact(key PlanKey, request PlanRequest, apply map[Field]driver.CapabilityRequest, source RecoveryBinding) (PlanArtifact, error) {
	if len(apply) == 0 || len(apply) != len(request.Schedule.Changes) {
		return PlanArtifact{}, ErrInvalidPlan
	}
	return newPlanArtifact(key, request, apply, &source)
}

func bindExecution(review *PlanReview, desired intent.CanonicalWorkspace, apply map[Field]driver.CapabilityRequest) error {
	review.APIVersion = executionPlanVersion
	if review.Recovery != nil {
		review.APIVersion = recoveryPlanVersion
	}
	review.PreviewOnly = false
	inventory := make(map[intent.ResourceID]intent.CanonicalDevice, len(desired.Devices))
	for _, device := range desired.Devices {
		inventory[device.ID] = device
	}
	scope := desired.Management.Ownership
	if desired.Management.Mode == intent.ModeAuthoritative {
		scope = desired.Management.Boundaries
	}
	fields, err := scopeFields(scope, inventory, desired.ID.Name)
	if err != nil {
		return err
	}
	for i := range review.Changes {
		change := &review.Changes[i]
		capability, ok := apply[change.Field]
		if !ok || !fields[change.Field] || (change.Kind == driver.ChangeDelete && desired.Management.Deletion == intent.DeletionPreserve) {
			return ErrInvalidPlan
		}
		change.Apply = &capability
	}
	if !validExecutionReview(*review) {
		return ErrInvalidPlan
	}
	return nil
}

func validExecutionReview(review PlanReview) bool {
	binding := review.Binding
	if review.Recovery != nil && (review.Recovery.Run <= 0 || review.Recovery.Plan == (PlanDigest{}) || binding.Mode != intent.ModeScoped) {
		return false
	}
	if len(review.Blockers) != 0 || len(review.Proposals) != 0 || len(review.Changes) == 0 ||
		review.CreatedAt.IsZero() || !review.ExpiresAt.After(review.CreatedAt) ||
		!validResource(binding.Workspace, binding.Workspace.Name, intent.WorkspaceKind) ||
		(binding.Mode != intent.ModeScoped && binding.Mode != intent.ModeAuthoritative) {
		return false
	}
	targets := make(map[intent.ResourceID]bool, len(binding.Targets))
	for _, target := range binding.Targets {
		if targets[target.Device] || !validResource(target.Device, binding.Workspace.Name, intent.DeviceKind) ||
			target.Driver == "" || len(target.Snapshots) == 0 {
			return false
		}
		targets[target.Device] = true
	}
	seen := make(map[Field]bool, len(review.Changes))
	for _, change := range review.Changes {
		if review.Recovery != nil && (change.Resource.Kind != intent.InterfaceKind || change.Kind != driver.ChangeUpdate ||
			(change.Name != "adminState" && change.Name != "mtu") || change.ValueDigest != nil ||
			len(change.Before) == 0 || len(change.After) == 0) {
			return false
		}
		capability := change.Apply
		if capability == nil || capability.Operation != driver.OperationApply || capability.Mode != binding.Mode ||
			capability.Platform == "" || capability.OSRelease == "" || capability.Transport == "" || capability.Transport == driver.TransportOffline ||
			capability.Feature != observationFeature(change.Resource.Kind) || len(change.Native) == 0 ||
			!targets[change.Device] || !planFieldAllowed(binding, change.Field) || seen[change.Field] || !validRisk(change.ScheduledChange) {
			return false
		}
		for i, prerequisite := range change.DependsOn {
			if !seen[prerequisite] || (i > 0 && compareField(change.DependsOn[i-1], prerequisite) >= 0) {
				return false
			}
		}
		for _, action := range change.Native {
			if !action.Kind.Valid() || action.Resource != change.Resource || action.PayloadDigest == (PlanDigest{}) {
				return false
			}
		}
		seen[change.Field] = true
	}
	return true
}

// KnownValue returns a canonical value or a confirmed absence for the
// requested field. Missing, unknown and malformed values are rejected.
func KnownValue(field Field, observation driver.ObservedField) (json.RawMessage, bool) {
	if field.Resource != observation.Resource || field.Name != observation.Field {
		return nil, false
	}
	switch observation.State {
	case intent.ObservationAbsent:
		return nil, len(observation.Value) == 0
	case intent.ObservationPresent:
		return normalizeValue(field, observation.Value)
	default:
		return nil, false
	}
}

// CheckReviewedChanges compares the reviewed values and their redacted
// commitments with the observed baseline and canonical intent.
func CheckReviewedChanges(key PlanKey, changes []PlanChange, baseline map[Field]json.RawMessage, desired intent.CanonicalWorkspace) error {
	index := indexDesired(desired)
	for _, change := range changes {
		before, known := baseline[change.Field]
		if !known {
			return ErrStalePlan
		}
		if err := checkReviewedChange(key, change, before, desired.ID.Name, index); err != nil {
			return err
		}
	}
	return nil
}

func checkReviewedChange(key PlanKey, change PlanChange, before json.RawMessage, workspace intent.Name, index desiredIndex) error {
	after, valid := index.normalized(change.Field)
	if !valid {
		return ErrInvalidPlan
	}
	original, valid := normalizeChange(workspace, Change{Field: change.Field, Kind: change.Kind, Before: before, After: after})
	if !valid {
		return ErrStalePlan
	}
	visible, digest, err := redactPlanChange(key, original)
	if err != nil {
		return err
	}
	if !bytes.Equal(visible.Before, change.Before) || !bytes.Equal(visible.After, change.After) ||
		(digest == nil) != (change.ValueDigest == nil) || (digest != nil && *digest != *change.ValueDigest) {
		return ErrStalePlan
	}
	return nil
}

func (field Field) Feature() driver.Feature {
	return observationFeature(field.Resource.Kind)
}

func (change PlanChange) NeedsReferenceCheck() bool {
	return requiresReferenceCheck(change.Change)
}

// CheckNativeOperations verifies exact payloads and ordering before handing
// an internal caller independent copies. Preview text carries no authority.
func CheckNativeOperations(key PlanKey, change PlanChange, operations []driver.NativeOperation) ([]driver.OperationRequest, error) {
	if key == (PlanKey{}) || change.Apply == nil || len(operations) != len(change.Native) {
		return nil, ErrInvalidPlan
	}
	requests := make([]driver.OperationRequest, len(operations))
	for i, operation := range operations {
		operation.Payload = bytes.Clone(operation.Payload)
		operation.Preview = ""
		action, err := summarizeNative(key, change.Field, operation)
		if err != nil || action != change.Native[i] {
			return nil, ErrPlanMismatch
		}
		requests[i] = driver.OperationRequest{Target: driver.Target{Device: change.Device, Capability: *change.Apply}, Operation: operation}
	}
	return requests, nil
}
