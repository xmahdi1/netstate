package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

// PlanLabRecovery prepares a separate plan to restore the saved MTU.
func (s Service) PlanLabRecovery(ctx context.Context, req LabRecoveryRequest, path string, now time.Time) (PlanView, error) {
	if req.SourceRun <= 0 || req.SourceArtifact == "" || len(req.SnapshotIDs) != 1 || path == "" {
		return PlanView{}, ErrLabApplyScope
	}
	req.MaxAge = LabPlanMaxAge
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	loaded, err := loadPlanningState(ctx, req.PlanningRequest, now)
	if err != nil {
		return PlanView{}, err
	}
	defer loaded.close()
	candidate, err := buildLabRecovery(ctx, loaded, req.LabPlanRequest, req.SourceRun, labPlanFile(req.SourceArtifact), now, loaded.expires)
	if err != nil {
		return PlanView{}, err
	}
	return savePlanView(ctx, candidate.artifact, path)
}

func (p PreparedWorkspace) IssueLabRecovery(ctx context.Context, req LabPlanRequest, sourceRun state.RunID, now time.Time) (PlanView, error) {
	if sourceRun <= 0 || req.RecoverySource == nil || len(req.SnapshotIDs) != 1 {
		return PlanView{}, ErrLabApplyScope
	}
	req.MaxAge = LabPlanMaxAge
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	loaded, err := openPlanningWorkspace(ctx, req.PlanningRequest, now, state.OpenReadOnly, p.registry, p.workspace.Desired)
	if err != nil {
		return PlanView{}, err
	}
	defer loaded.close()
	candidate, err := buildLabRecovery(ctx, loaded, req, sourceRun, labPlanFromReview(*req.RecoverySource), now, loaded.expires)
	if err != nil {
		return PlanView{}, err
	}
	return savePlanView(ctx, candidate.artifact, "")
}

func buildLabRecovery(ctx context.Context, loaded *planningState, req LabPlanRequest, run state.RunID, source labPlanSource,
	created, expires time.Time) (labPlanCandidate, error) {
	target, err := newLabApplyTarget(ctx, loaded, req.Enrollment)
	if err != nil {
		return labPlanCandidate{}, err
	}
	key := loaded.planKey()
	defer clear(key[:])
	recovery, err := target.buildRecovery(ctx, loaded, run, source, key, created, expires)
	return labPlanCandidate{artifact: recovery.Artifact, registry: loaded.registry, target: target}, err
}

type labPlanSource func(context.Context, planner.PlanDigest) (planner.PlanArtifact, error)

func labPlanFile(path string) labPlanSource {
	return func(ctx context.Context, expected planner.PlanDigest) (planner.PlanArtifact, error) {
		return readPlanFile(ctx, path, expected)
	}
}

func labPlanFromReview(view PlanView) labPlanSource {
	return func(ctx context.Context, expected planner.PlanDigest) (planner.PlanArtifact, error) {
		if err := ctx.Err(); err != nil {
			return planner.PlanArtifact{}, err
		}
		data, err := json.Marshal(struct {
			ID   planner.PlanDigest `json:"id"`
			Plan planner.PlanReview `json:"plan"`
		}{ID: view.ID, Plan: view.Plan})
		if err != nil {
			return planner.PlanArtifact{}, err
		}
		return planner.OpenPlanArtifact(data, expected)
	}
}

func (t *labApplyTarget) buildRecovery(ctx context.Context, loaded *planningState, run state.RunID, read labPlanSource,
	key planner.PlanKey, created, expires time.Time) (execution.RecoveryPlan, error) {
	journal, err := loaded.store.ExecutionJournal(ctx, run)
	if err != nil {
		return execution.RecoveryPlan{}, err
	}
	artifact, err := read(ctx, planner.PlanDigest(journal.Plan))
	if err != nil {
		return execution.RecoveryPlan{}, err
	}
	review, err := labJournalReview(artifact, journal)
	if err != nil || review.Recovery != nil || review.Changes[0].Field != t.field {
		return execution.RecoveryPlan{}, errors.Join(planner.ErrPlanMismatch, err)
	}
	current, err := loaded.planInputs(ctx)
	if err != nil {
		return execution.RecoveryPlan{}, err
	}
	current.PolicyDigest = t.policyDigest(current.PolicyDigest)
	if current.PolicyDigest != review.Binding.PolicyDigest {
		return execution.RecoveryPlan{}, preflight.ErrIdentity
	}
	source, err := json.Marshal(artifact)
	if err != nil {
		return execution.RecoveryPlan{}, err
	}
	return execution.PlanRecovery(ctx, loaded.store, execution.RecoveryPlanRequest{
		SourceRun: run, Artifact: source, Original: archiveLabInputs(review, loaded.desired), Current: current, Key: key,
		SnapshotKeys: loaded.snapshotKey, CreatedAt: created, ExpiresAt: expires,
		Evidence: map[planner.Field]planner.ChangeEvidence{t.field: {ManagementImpact: planner.ManagementPathUnaffected}},
		Planners: map[driver.Target]driver.Planner{t.writer.Target(): t.writer},
	})
}

func readLabJournalPlan(ctx context.Context, path string, journal state.ExecutionJournal) (planner.PlanArtifact, planner.PlanReview, error) {
	artifact, err := readPlanFile(ctx, path, planner.PlanDigest(journal.Plan))
	if err != nil {
		return planner.PlanArtifact{}, planner.PlanReview{}, err
	}
	review, err := labJournalReview(artifact, journal)
	return artifact, review, err
}

func labJournalReview(artifact planner.PlanArtifact, journal state.ExecutionJournal) (planner.PlanReview, error) {
	review, err := artifact.Review()
	if err != nil {
		return planner.PlanReview{}, err
	}
	if review.PreviewOnly || len(review.Changes) != 1 || len(review.Binding.Targets) != 1 ||
		len(review.Binding.Targets[0].Snapshots) != 1 {
		return planner.PlanReview{}, ErrLabApplyScope
	}
	change := review.Changes[0]
	if change.Resource.Kind != intent.InterfaceKind || change.Name != "mtu" || change.Kind != driver.ChangeUpdate || len(change.Native) != 1 ||
		(review.Recovery == nil && journal.RecoveryOf != 0) || (review.Recovery != nil && review.Recovery.Run != journal.RecoveryOf) {
		return planner.PlanReview{}, planner.ErrPlanMismatch
	}
	return review, nil
}

func archiveLabInputs(review planner.PlanReview, desired intent.CanonicalWorkspace) planner.PlanInputs {
	return planner.PlanInputs{Desired: desired, EngineDigest: review.Binding.EngineDigest,
		PolicyDigest: review.Binding.PolicyDigest, Targets: slices.Clone(review.Binding.Targets)}
}

func openLabWorkspace(ctx context.Context, req LabPlanRequest) (*planningState, error) {
	registry, err := builtInDrivers()
	if err != nil {
		return nil, err
	}
	desired, err := intent.LoadCanonicalWorkspace(req.Manifest, registry.ExtensionSchemas()...)
	if err != nil {
		return nil, err
	}
	key, err := state.FileSnapshotKeys(req.KeyFile)(ctx, desired.ID.Name)
	if err != nil || key == ([32]byte{}) {
		return nil, state.ErrSnapshotKey
	}
	defer clear(key[:])
	store, err := state.OpenExisting(ctx, req.StateDir, desired.ID.Name)
	if err != nil {
		return nil, err
	}
	return &planningState{store: store, key: key, registry: registry, desired: desired}, nil
}

func (p *planningState) selectArchivedLabSnapshot(ctx context.Context, review planner.PlanReview) (driver.Observation, error) {
	original := review.Binding.Targets[0].Snapshots[0]
	metadata, err := p.store.Snapshot(ctx, original.ID)
	if err != nil {
		return driver.Observation{}, err
	}
	if metadata.Device != original.Device || state.Digest(original.Digest) != metadata.Digest ||
		!metadata.CapturedAt.Equal(original.CapturedAt) || original.Device != review.Changes[0].Device {
		return driver.Observation{}, planner.ErrPlanMismatch
	}
	p.observations = map[intent.ResourceID][]planner.PlanSnapshot{original.Device: {original}}
	return p.store.Observation(ctx, original.ID, p.snapshotKey)
}

func restoredLabArchiveInputs(review planner.PlanReview, desired intent.CanonicalWorkspace) (planner.PlanInputs, error) {
	if review.Recovery == nil {
		return archiveLabInputs(review, desired), nil
	}
	change := review.Changes[0]
	index := slices.IndexFunc(desired.Interfaces, func(link intent.CanonicalInterface) bool {
		return link.Target.Device == change.Device && link.Target.Interface.Name == change.Resource.Name
	})
	if index < 0 {
		return planner.PlanInputs{}, planner.ErrPlanMismatch
	}
	desired.Interfaces = slices.Clone(desired.Interfaces)
	if err := json.Unmarshal(change.After, &desired.Interfaces[index].MTU); err != nil {
		return planner.PlanInputs{}, planner.ErrPlanMismatch
	}
	return archiveLabInputs(review, desired), nil
}

// ReconcileLab obtains read-only evidence after the operator confirms the
// earlier device request settled. It never uses the enrolled write channel.
func (s Service) ReconcileLab(ctx context.Context, req LabReconcileRequest) (LabApplyView, error) {
	if !req.ConfirmedSettled {
		return LabApplyView{}, preflight.ErrApproval
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	loaded, err := openLabWorkspace(ctx, req.LabPlanRequest)
	if err != nil {
		return LabApplyView{}, err
	}
	defer loaded.close()
	journal, err := loaded.store.ExecutionJournal(ctx, req.Run)
	if err != nil {
		return LabApplyView{}, err
	}
	if journal.InterruptedAt.IsZero() || !journal.FinishedAt.IsZero() {
		return LabApplyView{}, state.ErrExecutionState
	}
	artifact, review, err := readLabJournalPlan(ctx, req.Artifact, journal)
	if err != nil {
		return LabApplyView{}, err
	}
	baseline, err := loaded.selectArchivedLabSnapshot(ctx, review)
	if err != nil {
		return LabApplyView{}, err
	}
	key := loaded.planKey()
	defer clear(key[:])
	original, err := restoredLabArchiveInputs(review, loaded.desired)
	if err != nil {
		return LabApplyView{}, err
	}
	if err := artifact.CheckInputs(key, original); err != nil {
		return LabApplyView{}, err
	}
	settledAt := time.Now().UTC()
	readback := LabVerificationView{Field: review.Changes[0].Field, Expected: review.Changes[0].After, Status: state.VerificationUnknown}
	if err := verifyLabReadback(ctx, loaded, req.Enrollment, baseline, *review.Changes[0].Apply, review.Binding.PolicyDigest, &readback); err != nil {
		return LabApplyView{}, err
	}
	view := LabApplyView{APIVersion: "netstate.io/reconciliation/v1alpha1", Workspace: loaded.desired.ID.Name, Run: journalHistoryRun(journal),
		Observed: readback.Observed, SnapshotID: readback.SnapshotID}
	if readback.SnapshotID == 0 {
		return view, errors.Join(execution.ErrManualRecovery, errors.New(readback.Reason))
	}
	metadata, err := loaded.store.Snapshot(ctx, readback.SnapshotID)
	if err != nil {
		return view, err
	}
	loaded.observations = map[intent.ResourceID][]planner.PlanSnapshot{metadata.Device: {planner.SnapshotBinding(readback.SnapshotID, metadata)}}
	current, err := loaded.planInputs(ctx)
	if err != nil {
		return view, err
	}
	data, err := json.Marshal(artifact)
	if err != nil {
		return view, err
	}
	if err := execution.ReconcileInterrupted(ctx, loaded.store, execution.ReconcileRequest{Run: req.Run, Artifact: data,
		Original: original, Current: current, Key: key, SnapshotKeys: loaded.snapshotKey, SettledAt: settledAt}); err != nil {
		return view, err
	}
	journal, err = loaded.store.ExecutionJournal(ctx, req.Run)
	if err != nil {
		return view, errors.Join(execution.ErrJournal, err)
	}
	view.Run = journalHistoryRun(journal)
	return view, nil
}
