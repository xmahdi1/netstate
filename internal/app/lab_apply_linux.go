package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

type labApplyDriver struct {
	linuxfrr.Driver
	*linuxfrr.LocalInterfaceWriter
}

func (d labApplyDriver) Capabilities() driver.Capabilities {
	caps := d.Driver.Capabilities()
	caps.Entries = append(caps.Entries, driver.Capability{CapabilityRequest: d.Target().Capability,
		Evidence: driver.EvidenceLab, EvidenceRef: "internal/drivers/linuxfrr/interface_apply_lab_linux_test.go"})
	return caps
}

type labApplyTarget struct {
	field       planner.Field
	actor       string
	fingerprint string
	link        [2]int
	opener      *linuxfrr.LocalInterfaceOpener
	writer      *linuxfrr.LocalInterfaceWriter
	reader      *discovery.Service
}

func newLabApplyTarget(ctx context.Context, loaded *planningState, path string) (*labApplyTarget, error) {
	management := loaded.desired.Management
	if management.Mode != intent.ModeScoped || management.Deletion != intent.DeletionPreserve || len(management.Ownership) != 1 {
		return nil, ErrLabApplyScope
	}
	scope := management.Ownership[0]
	if scope.Resource.Kind != intent.InterfaceKind || !slices.Equal(scope.Fields, []intent.ManagedField{"mtu"}) ||
		len(loaded.observations) != 1 || len(loaded.observations[scope.Device]) != 1 {
		return nil, ErrLabApplyScope
	}
	enrollment, err := readLabEnrollment(path)
	if err != nil {
		return nil, err
	}
	name := string(scope.Device.Name)
	if scope.Device.Scope != "" {
		name = string(scope.Device.Scope) + "/" + name
	}
	device, err := enrolledLabDevice(loaded.desired, name, enrollment)
	if err != nil || enrollment.Feature != driver.FeatureInterface {
		return nil, ErrLabApplyScope
	}
	readScope, _, err := labScope(device, enrollment)
	if err != nil || !slices.ContainsFunc(readScope, func(entry intent.ManagedResourceFields) bool {
		return entry.Resource == scope.Resource && slices.Contains(entry.Fields, intent.ManagedField("mtu"))
	}) {
		return nil, ErrLabApplyScope
	}
	opener, err := linuxfrr.NewLocalInterfaceOpener(device, enrollment.Fingerprint, "/usr/sbin/ip")
	if err != nil {
		return nil, err
	}
	link, err := opener.IsolatedLink(ctx, scope.Resource)
	if err != nil {
		return nil, errors.Join(preflight.ErrUnsafe, err)
	}
	target := &labApplyTarget{field: planner.Field{Device: device.ID, Resource: scope.Resource, Name: "mtu"},
		actor: fmt.Sprintf("uid:%d", os.Geteuid()), fingerprint: enrollment.Fingerprint, link: link, opener: opener}
	target.writer, err = linuxfrr.NewLocalInterfaceWriter(ctx, opener, management.Ownership, func(ctx context.Context, step driver.WritePrecondition) error {
		_, err := target.CheckWrite(ctx, preflight.WriteCheck{Target: step.Request.Target, Field: target.field, Fingerprint: step.Fingerprint})
		return err
	})
	if err != nil {
		return nil, err
	}
	loaded.registry, err = driver.NewRegistry(labApplyDriver{LocalInterfaceWriter: target.writer})
	if err != nil {
		return nil, err
	}
	bound := discovery.Enrollment{Target: opener.Target(), Fingerprint: enrollment.Fingerprint, Scope: readScope}
	target.reader, err = discovery.New(loaded.registry, loaded.desired.Devices, []discovery.Enrollment{bound}, opener, 10*time.Second)
	return target, err
}

func (t *labApplyTarget) Authorize(ctx context.Context, req preflight.Authorization) error {
	switch req.Action {
	case preflight.ApproveAction, preflight.ApplyAction, preflight.ApproveRecoveryAction, preflight.RecoverAction:
	default:
		return preflight.ErrAuthorization
	}
	if req.Actor != t.actor || req.ApprovedBy != t.actor || req.Field != t.field || req.Kind != driver.ChangeUpdate ||
		req.Capability != t.writer.Target().Capability {
		return preflight.ErrAuthorization
	}
	return ctx.Err()
}

func (t *labApplyTarget) Discover(ctx context.Context, request driver.ObservationRequest) (driver.Observation, error) {
	return t.reader.Discover(ctx, request)
}

func (t *labApplyTarget) CheckStep(ctx context.Context, step driver.WritePrecondition) error {
	return t.writer.CheckStep(ctx, step)
}

func (t *labApplyTarget) Execute(ctx context.Context, request driver.OperationRequest) (driver.MutationResult, error) {
	if _, err := t.CheckWrite(ctx, preflight.WriteCheck{Target: request.Target, Field: t.field, Fingerprint: t.fingerprint}); err != nil {
		return driver.MutationResult{Outcome: driver.OutcomeNotApplied}, err
	}
	return t.writer.Execute(ctx, request)
}

func (t *labApplyTarget) CheckWrite(ctx context.Context, req preflight.WriteCheck) (preflight.WriteEvidence, error) {
	if req.Target != t.writer.Target() || req.Field != t.field || req.Fingerprint != t.fingerprint {
		return preflight.WriteEvidence{}, preflight.ErrIdentity
	}
	link, err := t.opener.IsolatedLink(ctx, t.field.Resource)
	if err != nil || link != t.link {
		return preflight.WriteEvidence{}, errors.Join(linuxfrr.ErrLabIsolation, err)
	}
	// An inverse MTU operation is checked when making the plan. The isolated
	// shell retains access to the namespace even if the veth stops forwarding.
	return preflight.WriteEvidence{Target: req.Target, Fingerprint: req.Fingerprint,
		ManagementImpact: planner.ManagementPathUnaffected, RecoveryReady: true}, nil
}

func (t *labApplyTarget) planOperation(ctx context.Context, change planner.Change) ([]driver.NativeOperation, error) {
	if change.Field != t.field || change.Kind != driver.ChangeUpdate {
		return nil, ErrLabApplyScope
	}
	before := driver.ObservedField{Resource: change.Resource, Field: change.Name, State: intent.ObservationPresent, Value: change.Before}
	after := before
	after.Value = change.After
	request := driver.PlanRequest{Target: t.writer.Target(), Resource: change.Resource, Change: change.Kind,
		Before: []driver.ObservedField{before}, After: []driver.ObservedField{after}}
	ops, err := t.writer.Plan(ctx, request)
	if err != nil {
		return nil, err
	}
	request.Before, request.After = request.After, request.Before
	if _, err := t.writer.Plan(ctx, request); err != nil {
		return nil, err
	}
	return ops, nil
}

func (t *labApplyTarget) buildPlan(ctx context.Context, loaded *planningState, ids []int64, key planner.PlanKey,
	created, expires time.Time) (planner.PlanArtifact, planner.PlanInputs, map[planner.Field][]driver.NativeOperation, error) {
	inputs, err := loaded.planInputs(ctx)
	if err != nil {
		return planner.PlanArtifact{}, planner.PlanInputs{}, nil, err
	}
	// The isolation proof and local actor are part of the reviewed policy.
	inputs.PolicyDigest = t.policyDigest(inputs.PolicyDigest)
	diff, err := planner.DiffScoped(ctx, loaded.store, loaded.snapshotKey, planner.DiffRequest{Desired: loaded.desired, SnapshotIDs: ids})
	if err != nil {
		return planner.PlanArtifact{}, planner.PlanInputs{}, nil, err
	}
	scheduleRequest := planner.ScheduleRequest{Diff: diff}
	if len(diff.Changes) != 0 {
		scheduleRequest.Evidence = map[planner.Field]planner.ChangeEvidence{t.field: {ManagementImpact: planner.ManagementPathUnaffected}}
	}
	schedule, err := planner.ScheduleChanges(scheduleRequest)
	if err != nil {
		return planner.PlanArtifact{}, planner.PlanInputs{}, nil, err
	}
	request := planner.PlanRequest{Inputs: inputs, CreatedAt: created, ExpiresAt: expires, Schedule: schedule}
	if len(schedule.Changes) == 0 {
		artifact, err := planner.NewPlanArtifact(key, request)
		return artifact, inputs, nil, err
	}
	ops, err := t.planOperation(ctx, schedule.Changes[0].Change)
	if err != nil {
		return planner.PlanArtifact{}, planner.PlanInputs{}, nil, err
	}
	native := map[planner.Field][]driver.NativeOperation{t.field: ops}
	request.Native = native
	artifact, err := planner.NewExecutionArtifact(key, request, map[planner.Field]driver.CapabilityRequest{t.field: t.writer.Target().Capability})
	return artifact, inputs, native, err
}

func (t *labApplyTarget) policyDigest(ownership planner.PlanDigest) planner.PlanDigest {
	policy := fmt.Sprintf("netstate/lab-mtu/v1\x00%x\x00%s\x00%s\x00%d\x00%d", ownership, t.actor, t.fingerprint, t.link[0], t.link[1])
	return sha256.Sum256([]byte(policy))
}

func (s Service) PlanLab(ctx context.Context, req LabPlanRequest, path string, now time.Time) (PlanView, error) {
	if req.MaxAge <= 0 || req.MaxAge > LabPlanMaxAge || len(req.SnapshotIDs) != 1 || path == "" {
		return PlanView{}, ErrLabApplyScope
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	loaded, err := loadPlanningState(ctx, req.PlanningRequest, now)
	if err != nil {
		return PlanView{}, err
	}
	defer loaded.close()
	candidate, err := buildLabPlan(ctx, loaded, req, now, loaded.expires)
	if err != nil {
		return PlanView{}, err
	}
	return savePlanView(ctx, candidate.artifact, path)
}

type labPlanCandidate struct {
	artifact planner.PlanArtifact
	registry driver.Registry
	target   *labApplyTarget
}

func buildLabPlan(ctx context.Context, loaded *planningState, req LabPlanRequest, created, expires time.Time) (labPlanCandidate, error) {
	target, err := newLabApplyTarget(ctx, loaded, req.Enrollment)
	if err != nil {
		return labPlanCandidate{}, err
	}
	key := loaded.planKey()
	defer clear(key[:])
	artifact, _, _, err := target.buildPlan(ctx, loaded, req.SnapshotIDs, key, created, expires)
	return labPlanCandidate{artifact: artifact, registry: loaded.registry, target: target}, err
}

// IssueLabPlan applies the same qualification as the CLI using a stored revision.
func (p PreparedWorkspace) IssueLabPlan(ctx context.Context, req LabPlanRequest, now time.Time) (PlanView, error) {
	candidate, err := p.qualifyLabPlan(ctx, req, now, nil)
	if err != nil {
		return PlanView{}, err
	}
	return savePlanView(ctx, candidate.artifact, "")
}

// ApproveLabPlan reconstructs the exact reviewed plan before applying the
// preflight gate's approval policy. It never dispatches an operation.
func (p PreparedWorkspace) ApproveLabPlan(ctx context.Context, req LabPlanRequest, view PlanView, allowHighRisk bool, now time.Time) error {
	if view.Plan.PreviewOnly {
		return preflight.ErrPreview
	}
	if (view.Plan.Recovery != nil) != (req.RecoverySource != nil) {
		return ErrLabApplyScope
	}
	candidate, err := p.qualifyLabPlan(ctx, req, now, &view)
	if err != nil {
		return err
	}
	gate, err := preflight.New(candidate.registry, candidate.target, candidate.target, 10*time.Second)
	if err != nil {
		return err
	}
	_, err = gate.Approve(ctx, candidate.artifact, preflight.ApprovalRequest{
		Actor: candidate.target.actor, ConfirmedPlanID: view.ID, ExpiresAt: view.Plan.ExpiresAt, AllowHighRisk: allowHighRisk,
	})
	return err
}

func (p PreparedWorkspace) qualifyLabPlan(ctx context.Context, req LabPlanRequest, now time.Time, reviewed *PlanView) (labPlanCandidate, error) {
	if req.MaxAge <= 0 || req.MaxAge > LabPlanMaxAge || len(req.SnapshotIDs) != 1 {
		return labPlanCandidate{}, ErrLabApplyScope
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	loaded, err := openPlanningWorkspace(ctx, req.PlanningRequest, now, state.OpenReadOnly, p.registry, p.workspace.Desired)
	if err != nil {
		return labPlanCandidate{}, err
	}
	defer loaded.close()
	created, expires := now, loaded.expires
	if reviewed != nil {
		created, expires = reviewed.Plan.CreatedAt, reviewed.Plan.ExpiresAt
		if !now.Before(expires) || expires.After(loaded.expires) {
			return labPlanCandidate{}, planner.ErrStalePlan
		}
	}
	var candidate labPlanCandidate
	if reviewed != nil && reviewed.Plan.Recovery != nil {
		candidate, err = buildLabRecovery(ctx, loaded, req, reviewed.Plan.Recovery.Run,
			labPlanFromReview(*req.RecoverySource), created, expires)
	} else {
		candidate, err = buildLabPlan(ctx, loaded, req, created, expires)
	}
	if err != nil {
		return labPlanCandidate{}, err
	}
	if reviewed != nil && candidate.artifact.ID() != reviewed.ID {
		return labPlanCandidate{}, planner.ErrStalePlan
	}
	return candidate, nil
}

func (s Service) ApplyLab(ctx context.Context, req LabApplyRequest, now time.Time) (LabApplyView, error) {
	if !req.AllowWrite || req.Confirmed == (planner.PlanDigest{}) {
		return LabApplyView{}, preflight.ErrApproval
	}
	view, err := s.ShowPlan(ctx, req.Artifact, req.Confirmed, now)
	if err != nil {
		return LabApplyView{}, err
	}
	open := func(ctx context.Context, req PlanningRequest, now time.Time) (*planningState, error) {
		return openPlanningState(ctx, req, now, state.OpenExisting)
	}
	var source labPlanSource
	if req.SourceArtifact != "" {
		source = labPlanFile(req.SourceArtifact)
	}
	return applyLabReview(ctx, req.LabPlanRequest, view, source, now,
		LabExecutionApproval{ExpiresAt: view.Plan.ExpiresAt, AllowHighRisk: true}, open)
}

func (p PreparedWorkspace) ApplyApprovedLabPlan(ctx context.Context, req LabPlanRequest, view PlanView,
	approval LabExecutionApproval, now time.Time) (LabApplyView, error) {
	if approval.Authorize == nil || approval.RecordRun == nil {
		return LabApplyView{}, preflight.ErrApproval
	}
	open := func(ctx context.Context, req PlanningRequest, now time.Time) (*planningState, error) {
		return openPlanningWorkspace(ctx, req, now, state.OpenExisting, p.registry, p.workspace.Desired)
	}
	var source labPlanSource
	if req.RecoverySource != nil {
		source = labPlanFromReview(*req.RecoverySource)
	}
	return applyLabReview(ctx, req, view, source, now, approval, open)
}

func applyLabReview(ctx context.Context, req LabPlanRequest, view PlanView, sourcePlan labPlanSource, now time.Time,
	approval LabExecutionApproval, open func(context.Context, PlanningRequest, time.Time) (*planningState, error)) (LabApplyView, error) {
	if view.Plan.PreviewOnly {
		return LabApplyView{}, preflight.ErrPreview
	}
	if (view.Plan.Recovery != nil) != (sourcePlan != nil) {
		return LabApplyView{}, fmt.Errorf("%w: recovery requires the original file with --source-plan", preflight.ErrApproval)
	}
	if view.ID == (planner.PlanDigest{}) || view.Expired || !now.Before(view.Plan.ExpiresAt) || now.Before(view.Plan.CreatedAt) {
		return LabApplyView{}, planner.ErrStalePlan
	}
	if !now.Before(approval.ExpiresAt) || approval.ExpiresAt.After(view.Plan.ExpiresAt) {
		return LabApplyView{}, preflight.ErrApproval
	}
	targets := view.Plan.Binding.Targets
	if len(targets) != 1 || len(targets[0].Snapshots) != 1 || len(view.Plan.Changes) != 1 {
		return LabApplyView{}, ErrLabApplyScope
	}
	req.SnapshotIDs = []int64{targets[0].Snapshots[0].ID}
	req.MaxAge = LabPlanMaxAge
	loaded, err := open(ctx, req.PlanningRequest, now)
	if err != nil {
		return LabApplyView{}, err
	}
	defer loaded.close()
	if view.Plan.ExpiresAt.After(loaded.expires) {
		return LabApplyView{}, planner.ErrStalePlan
	}
	prepare, stop := context.WithTimeout(ctx, 10*time.Second)
	target, err := newLabApplyTarget(prepare, loaded, req.Enrollment)
	if err != nil {
		stop()
		return LabApplyView{}, err
	}
	key := loaded.planKey()
	defer clear(key[:])
	var artifact planner.PlanArtifact
	var inputs planner.PlanInputs
	var native map[planner.Field][]driver.NativeOperation
	if source := view.Plan.Recovery; source != nil {
		var recovered execution.RecoveryPlan
		recovered, err = target.buildRecovery(prepare, loaded, source.Run, sourcePlan, key, view.Plan.CreatedAt, view.Plan.ExpiresAt)
		artifact, inputs, native = recovered.Artifact, recovered.Inputs, recovered.Native
	} else {
		artifact, inputs, native, err = target.buildPlan(prepare, loaded, req.SnapshotIDs, key, view.Plan.CreatedAt, view.Plan.ExpiresAt)
	}
	stop()
	if err != nil {
		return LabApplyView{}, err
	}
	if artifact.ID() != view.ID {
		return LabApplyView{}, planner.ErrStalePlan
	}
	return runLabApply(ctx, loaded, target, artifact, inputs, native, key, view.Plan, approval)
}

type labApplyAuthorizer struct {
	target    *labApplyTarget
	authorize func(context.Context, preflight.Authorization) error
}

func (a labApplyAuthorizer) Authorize(ctx context.Context, request preflight.Authorization) error {
	if err := a.target.Authorize(ctx, request); err != nil {
		return err
	}
	if a.authorize != nil {
		return a.authorize(ctx, request)
	}
	return nil
}

func runLabApply(ctx context.Context, loaded *planningState, target *labApplyTarget, artifact planner.PlanArtifact,
	inputs planner.PlanInputs, native map[planner.Field][]driver.NativeOperation, key planner.PlanKey, review planner.PlanReview,
	decision LabExecutionApproval) (LabApplyView, error) {
	authorizer := labApplyAuthorizer{target: target, authorize: decision.Authorize}
	gate, err := preflight.New(loaded.registry, authorizer, target, 10*time.Second)
	if err != nil {
		return LabApplyView{}, err
	}
	approval, err := gate.Approve(ctx, artifact, preflight.ApprovalRequest{Actor: target.actor, ConfirmedPlanID: artifact.ID(),
		ExpiresAt: decision.ExpiresAt, AllowHighRisk: decision.AllowHighRisk})
	if err != nil {
		return LabApplyView{}, err
	}
	data, err := json.Marshal(artifact)
	if err != nil {
		return LabApplyView{}, err
	}
	plan := state.Plan{Digest: state.Digest(artifact.ID()), CreatedAt: review.CreatedAt}
	err = loaded.store.Update(ctx, func(w *state.Write) error { return w.RecordPlan(plan) })
	if errors.Is(err, state.ErrConflict) {
		recorded, readErr := loaded.store.Plan(ctx, plan.Digest)
		if readErr == nil && recorded.CreatedAt.Equal(plan.CreatedAt) {
			err = nil
		}
	}
	if err != nil {
		return LabApplyView{}, err
	}
	runner, err := execution.New(gate, loaded.store, target, execution.Options{RecordRun: decision.RecordRun})
	if err != nil {
		return LabApplyView{}, err
	}
	request := preflight.Request{Actor: target.actor, Artifact: data, Current: inputs,
		Key: key, SnapshotKeys: loaded.snapshotKey, Native: native}
	var run state.RunID
	if approval.Recovery().Run != 0 {
		var recovery execution.RecoveryResult
		recovery, err = runner.Recover(ctx, approval, request)
		run = recovery.Run
	} else {
		run, err = runner.Apply(ctx, approval, request)
	}
	if run == 0 {
		return LabApplyView{}, err
	}
	read, release := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer release()
	journal, readErr := loaded.store.ExecutionJournal(read, run)
	if readErr != nil {
		return LabApplyView{}, errors.Join(err, execution.ErrJournal, execution.ErrReobserve, readErr)
	}
	return LabApplyView{APIVersion: "netstate.io/apply/v1alpha1", Workspace: loaded.desired.ID.Name, Run: journalHistoryRun(journal)}, err
}
