package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

type applyRequest struct {
	PlanID     string `json:"planId"`
	ApprovalID string `json:"approvalId"`
}

func (routes *jobRoutes) applyPlan(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	var request applyRequest
	digest, ok := decodeJobRequest(w, r, &request)
	if !ok {
		return
	}
	correlation := CorrelationID(r.Context())
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !idempotencyKeyPattern.MatchString(keys[0]) ||
		!planDigestPattern.MatchString(request.PlanID) || request.PlanID != r.PathValue("planId") || !validWorkspaceID(request.ApprovalID) {
		writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx := r.Context()
	principal, _ := PrincipalFrom(ctx)
	submission := state.JobSubmission{
		ID: newCorrelationID(), WorkspaceID: workspace.metadata.ID, Actor: principal.ID(),
		Kind: state.JobApply, Target: request.PlanID, IdempotencyKey: keys[0], Digest: digest,
		Revision: workspace.metadata.Revision, CreatedAt: time.Now(),
	}
	job, err := routes.store.Replay(ctx, submission)
	if errors.Is(err, state.ErrNotFound) {
		job, err = routes.admitApply(ctx, workspace, submission, request)
	}
	if err != nil {
		writeApprovalError(w, r, err)
		return
	}
	writeAcceptedJob(w, r, job)
}

func (routes *jobRoutes) admitApply(ctx context.Context, workspace workspaceView,
	submission state.JobSubmission, request applyRequest) (state.Job, error) {
	view, policy, err := routes.currentApplyPlan(ctx, workspace, request.PlanID)
	if err != nil {
		return state.Job{}, err
	}
	if view.Plan.Recovery != nil && !routes.actorAllows(submission.Actor, submission.WorkspaceID, RunRecover) {
		return state.Job{}, preflight.ErrAuthorization
	}
	_, err = routes.applyApproval(ctx, workspace, request, view, policy)
	if err != nil {
		return state.Job{}, err
	}
	submission.Payload, err = json.Marshal(request)
	if err != nil {
		return state.Job{}, err
	}
	return routes.store.EnqueueApply(ctx, submission, state.ApplyApproval{ID: request.ApprovalID, PolicyDigest: policy})
}

func (routes *jobRoutes) currentApplyPlan(ctx context.Context, workspace workspaceView, id string) (app.PlanView, string, error) {
	view, revision, err := routes.loadPlan(ctx, workspace, id)
	if err != nil {
		return app.PlanView{}, "", err
	}
	if revision != workspace.metadata.Revision || !workspace.validation.Valid || !time.Now().Before(view.Plan.ExpiresAt) {
		return app.PlanView{}, "", planner.ErrStalePlan
	}
	if view.Plan.PreviewOnly || len(view.Plan.Blockers) != 0 || len(view.Plan.Changes) == 0 {
		return app.PlanView{}, "", preflight.ErrPreview
	}
	if routes.plans[workspace.metadata.ID].LabEnrollment == "" {
		return app.PlanView{}, "", app.ErrLabApplyScope
	}
	policy, err := view.Plan.Binding.PolicyDigest.MarshalText()
	return view, string(policy), err
}

func (routes *jobRoutes) applyApproval(ctx context.Context, workspace workspaceView, request applyRequest,
	view app.PlanView, policy string) (state.JobApproval, error) {
	approval, err := routes.store.Approval(ctx, workspace.metadata.ID, request.ApprovalID)
	if err != nil {
		return state.JobApproval{}, err
	}
	now := time.Now()
	if approval.PlanID != request.PlanID || approval.PolicyDigest != policy ||
		now.Before(approval.IssuedAt) || !now.Before(approval.ExpiresAt) || approval.ExpiresAt.After(view.Plan.ExpiresAt) {
		return state.JobApproval{}, state.ErrJobApprovalConflict
	}
	if !routes.actorAllows(approval.Actor, workspace.metadata.ID, PlanApprove) {
		return state.JobApproval{}, preflight.ErrAuthorization
	}
	return approval, nil
}

func (routes *jobRoutes) runApply(ctx context.Context, work state.JobWork, workspace workspaceView) (state.JobOutcome, error) {
	if work.Revision != workspace.metadata.Revision {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "revision_conflict"}, nil
	}
	var request applyRequest
	if err := json.Unmarshal(work.Payload, &request); err != nil {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "internal_error"}, nil
	}
	if request.PlanID != work.Target {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "approval_conflict"}, nil
	}
	view, policy, err := routes.currentApplyPlan(ctx, workspace, request.PlanID)
	if err != nil {
		return applyOutcome(app.LabApplyView{}, err)
	}
	approval, err := routes.applyApproval(ctx, workspace, request, view, policy)
	if err != nil {
		return applyOutcome(app.LabApplyView{}, err)
	}
	if approval.JobID != work.ID {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "approval_conflict"}, nil
	}
	config := routes.plans[work.WorkspaceID]
	if view.Plan.Recovery != nil && !routes.actorAllows(work.Actor, work.WorkspaceID, RunRecover) {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "forbidden"}, nil
	}
	source, err := routes.recoverySource(ctx, workspace, view)
	if err != nil {
		return applyOutcome(app.LabApplyView{}, err)
	}
	applied, err := workspace.prepared.ApplyApprovedLabPlan(ctx, app.LabPlanRequest{
		PlanningRequest: app.PlanningRequest{StateDir: config.StateDir, KeyFile: config.KeyFile},
		Enrollment:      config.LabEnrollment, RecoverySource: source,
	}, view, app.LabExecutionApproval{
		ExpiresAt: approval.ExpiresAt, AllowHighRisk: approval.AllowHighRisk,
		Authorize: func(ctx context.Context, request preflight.Authorization) error {
			if request.PlanID != view.ID || request.Policy != view.Plan.Binding.PolicyDigest ||
				!routes.actorAllows(approval.Actor, work.WorkspaceID, PlanApprove) ||
				!routes.actorAllows(work.Actor, work.WorkspaceID, PlanApply) ||
				(view.Plan.Recovery != nil && !routes.actorAllows(work.Actor, work.WorkspaceID, RunRecover)) {
				return preflight.ErrAuthorization
			}
			return ctx.Err()
		},
		RecordRun: func(ctx context.Context, run state.RunID) error {
			return routes.store.AttachRun(ctx, work.WorkspaceID, work.ID, run)
		},
	}, time.Now().UTC())
	return applyOutcome(applied, err)
}

func applyOutcome(view app.LabApplyView, err error) (state.JobOutcome, error) {
	outcome := state.JobOutcome{State: state.JobFailed, ProblemCode: "apply_failed", RunID: view.Run.ID}
	switch {
	case err == nil && view.Run.ID != 0:
		outcome.State, outcome.ProblemCode = state.JobSucceeded, ""
	case errors.Is(err, execution.ErrReobserve):
		outcome.State, outcome.ProblemCode = state.JobNeedsIntervention, "outcome_unknown"
	case errors.Is(err, execution.ErrManualRecovery):
		outcome.State, outcome.ProblemCode = state.JobNeedsIntervention, "recovery_required"
	case errors.Is(err, preflight.ErrAuthorization):
		outcome.ProblemCode = "forbidden"
	case errors.Is(err, preflight.ErrApproval), errors.Is(err, state.ErrJobApprovalConflict):
		outcome.ProblemCode = "approval_conflict"
	case errors.Is(err, planner.ErrStalePlan), errors.Is(err, planner.ErrPlanMismatch),
		errors.Is(err, app.ErrStaleObservation), errors.Is(err, preflight.ErrObservation):
		outcome.ProblemCode = "plan_stale"
	case errors.Is(err, state.ErrNotFound), errors.Is(err, app.ErrMissingObservation):
		outcome.ProblemCode = "not_found"
	case errors.Is(err, preflight.ErrPreview), errors.Is(err, app.ErrLabApplyScope), errors.Is(err, state.ErrUnsupportedPlatform):
		outcome.ProblemCode = "unsupported_feature"
	case errors.Is(err, state.ErrBusy), errors.Is(err, state.ErrExecutionLocked):
		outcome.ProblemCode = "workspace_locked"
	}
	if view.Run.ID != 0 {
		data, err := json.Marshal(view)
		if err != nil {
			return state.JobOutcome{}, err
		}
		outcome.Output = string(data)
	}
	return outcome, nil
}
