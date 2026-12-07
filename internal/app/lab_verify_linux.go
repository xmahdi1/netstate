package app

import (
	"bytes"
	"context"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

// VerifyLab reads the scoped MTU of a recorded lab apply. Readback is saved
// separately from the execution journal and only a match advances the baseline.
func (s Service) VerifyLab(ctx context.Context, req LabVerifyRequest) (LabVerificationView, error) {
	if req.Run <= 0 {
		return LabVerificationView{}, state.ErrInvalidRecord
	}
	registry, err := builtInDrivers()
	if err != nil {
		return LabVerificationView{}, err
	}
	desired, err := intent.LoadCanonicalWorkspace(req.Manifest, registry.ExtensionSchemas()...)
	if err != nil {
		return LabVerificationView{}, err
	}
	store, err := state.OpenExisting(ctx, req.StateDir, desired.ID.Name)
	if err != nil {
		return LabVerificationView{}, err
	}
	defer store.Close()
	journal, err := store.ExecutionJournal(ctx, req.Run)
	if err != nil {
		return LabVerificationView{}, err
	}
	if journal.FinishedAt.IsZero() || !journal.InterruptedAt.IsZero() || journal.RecoveryOf != 0 ||
		len(journal.Operations) != 1 || journal.Operations[0].Status != state.OperationApplied {
		return LabVerificationView{}, state.ErrExecutionState
	}
	artifact, err := readPlanFile(ctx, req.Artifact, planner.PlanDigest(journal.Plan))
	if err != nil {
		return LabVerificationView{}, err
	}
	review, err := artifact.Review()
	if err != nil {
		return LabVerificationView{}, err
	}
	if review.PreviewOnly || review.Recovery != nil || len(review.Changes) != 1 || len(review.Binding.Targets) != 1 ||
		len(review.Binding.Targets[0].Snapshots) != 1 {
		return LabVerificationView{}, ErrLabApplyScope
	}
	change := review.Changes[0]
	op := journal.Operations[0]
	if change.Resource.Kind != intent.InterfaceKind || change.Name != "mtu" || change.Kind != driver.ChangeUpdate ||
		len(change.Native) != 1 || op.Device != change.Device || op.Resource != change.Resource ||
		op.Digest != state.Digest(change.Native[0].PayloadDigest) {
		return LabVerificationView{}, planner.ErrPlanMismatch
	}
	keys := state.FileSnapshotKeys(req.KeyFile)
	key, err := keys(ctx, desired.ID.Name)
	if err != nil || key == ([32]byte{}) {
		return LabVerificationView{}, state.ErrSnapshotKey
	}
	defer clear(key[:])
	original := review.Binding.Targets[0].Snapshots[0]
	metadata, err := store.Snapshot(ctx, original.ID)
	if err != nil {
		return LabVerificationView{}, err
	}
	if metadata.Device != original.Device || state.Digest(original.Digest) != metadata.Digest ||
		!metadata.CapturedAt.Equal(original.CapturedAt) || original.Device != change.Device {
		return LabVerificationView{}, planner.ErrPlanMismatch
	}
	loaded := &planningState{store: store, key: key, registry: registry, desired: desired,
		observations: map[intent.ResourceID][]planner.PlanSnapshot{original.Device: {original}}}
	defer clear(loaded.key[:])
	planKey := loaded.planKey()
	defer clear(planKey[:])
	// An archived plan may be inspected after an upgrade or after expiration.
	// Its reviewed intent and inventory must still match the supplied workspace.
	if err := artifact.CheckInputs(planKey, planner.PlanInputs{Desired: desired, EngineDigest: review.Binding.EngineDigest,
		PolicyDigest: review.Binding.PolicyDigest, Targets: review.Binding.Targets}); err != nil {
		return LabVerificationView{}, err
	}
	baseline, err := store.Observation(ctx, original.ID, keys)
	if err != nil {
		return LabVerificationView{}, err
	}
	view := LabVerificationView{APIVersion: "netstate.io/verification/v1alpha1", Run: req.Run, Field: change.Field,
		Expected: change.After, Status: state.VerificationUnknown}
	read, stop := context.WithTimeout(ctx, 10*time.Second)
	err = verifyLabReadback(read, loaded, req.Enrollment, baseline, *change.Apply, review.Binding.PolicyDigest, &view)
	stop()
	if err != nil {
		return LabVerificationView{}, err
	}
	result := state.ExecutionVerification{Run: req.Run, Position: op.Position, Device: change.Device, Resource: change.Resource,
		Field: change.Name, Status: view.Status, SnapshotID: view.SnapshotID, CheckedAt: time.Now().UTC()}
	if err := store.RecordVerification(ctx, result); err != nil {
		return LabVerificationView{}, err
	}
	return view, nil
}

func verifyLabReadback(ctx context.Context, loaded *planningState, path string, baseline driver.Observation,
	apply driver.CapabilityRequest, policy planner.PlanDigest, view *LabVerificationView) error {
	target, err := newLabApplyTarget(ctx, loaded, path)
	if err != nil {
		view.Reason = "could not confirm the enrolled lab interface and namespace"
		return nil
	}
	ownership, err := loaded.policyDigest(ctx)
	if err != nil {
		return err
	}
	if target.field != view.Field || target.fingerprint != baseline.Fingerprint || target.policyDigest(ownership) != policy ||
		target.writer.Target().Capability != apply || target.opener.Target().Capability != baseline.Capability {
		view.Reason = "the device or interface identity differs from the execution plan"
		return nil
	}
	request := driver.ObservationRequest{Target: target.opener.Target(), Scope: []intent.ManagedResourceFields{{
		Device: view.Field.Device, Resource: view.Field.Resource, Fields: []intent.ManagedField{view.Field.Name},
	}}}
	observation, err := target.Discover(ctx, request)
	if err != nil || !observation.Complete || len(observation.Fields) != 1 {
		view.Reason = "the enrolled MTU could not be read"
		return nil
	}
	value, known := planner.KnownValue(view.Field, observation.Fields[0])
	if !known || value == nil {
		view.Reason = "the enrolled MTU could not be read"
		return nil
	}
	if _, err := target.CheckWrite(ctx, preflight.WriteCheck{Target: target.writer.Target(), Field: view.Field, Fingerprint: observation.Fingerprint}); err != nil {
		view.Reason = "the device or interface changed during readback"
		return nil
	}
	id, err := loaded.store.SaveObservation(ctx, observation, loaded.snapshotKey)
	if err != nil {
		return err
	}
	view.SnapshotID, view.Observed = id, value
	if !bytes.Equal(value, view.Expected) {
		view.Status = state.VerificationFail
		view.Reason = "the observed MTU differs from the applied value"
		return nil
	}
	view.Status = state.VerificationPass
	return nil
}
