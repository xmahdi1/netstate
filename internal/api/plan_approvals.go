package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

type approvalRequest struct {
	PlanID        string          `json:"planId"`
	AllowHighRisk json.RawMessage `json:"allowHighRisk"`
}

type approvalView struct {
	ID            string    `json:"id"`
	PlanID        string    `json:"planId"`
	Actor         string    `json:"actor"`
	PolicyDigest  string    `json:"policyDigest"`
	ExpiresAt     time.Time `json:"expiresAt"`
	AllowHighRisk bool      `json:"allowHighRisk"`
}

func (routes *jobRoutes) approvePlan(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	var request approvalRequest
	digest, ok := decodeJobRequest(w, r, &request)
	if !ok {
		return
	}
	correlation := CorrelationID(r.Context())
	keys := r.Header.Values("Idempotency-Key")
	planID := r.PathValue("planId")
	if len(keys) != 1 || !idempotencyKeyPattern.MatchString(keys[0]) ||
		!planDigestPattern.MatchString(planID) || planID != request.PlanID {
		writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
		return
	}
	highRisk := false
	if request.AllowHighRisk != nil {
		switch string(request.AllowHighRisk) {
		case "true":
			highRisk = true
		case "false":
		default:
			writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	principal, _ := PrincipalFrom(r.Context())
	submission := state.ApprovalSubmission{
		Approval: state.JobApproval{ID: newCorrelationID(), WorkspaceID: workspace.metadata.ID, PlanID: planID,
			Actor: principal.ID(), AllowHighRisk: highRisk},
		IdempotencyKey: keys[0], Digest: digest,
	}
	approval, err := routes.store.ReplayApproval(r.Context(), submission)
	if errors.Is(err, state.ErrNotFound) {
		approval, err = routes.recordPlanApproval(r, workspace, submission)
	}
	if err != nil {
		writeApprovalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(approvalView{
		ID: approval.ID, PlanID: approval.PlanID, Actor: approval.Actor, PolicyDigest: approval.PolicyDigest,
		ExpiresAt: approval.ExpiresAt, AllowHighRisk: approval.AllowHighRisk,
	})
}

func (routes *jobRoutes) recordPlanApproval(r *http.Request, workspace workspaceView, submission state.ApprovalSubmission) (state.JobApproval, error) {
	ctx := r.Context()
	view, revision, err := routes.loadPlan(ctx, workspace, submission.Approval.PlanID)
	if err != nil {
		return state.JobApproval{}, err
	}
	now := time.Now().UTC()
	if revision != workspace.metadata.Revision || !workspace.validation.Valid || !now.Before(view.Plan.ExpiresAt) {
		return state.JobApproval{}, planner.ErrStalePlan
	}
	if view.Plan.PreviewOnly || len(view.Plan.Blockers) != 0 || len(view.Plan.Changes) == 0 {
		return state.JobApproval{}, preflight.ErrPreview
	}
	config := routes.plans[workspace.metadata.ID]
	targets := view.Plan.Binding.Targets
	if config.LabEnrollment == "" || len(targets) != 1 || len(targets[0].Snapshots) != 1 {
		return state.JobApproval{}, app.ErrLabApplyScope
	}
	source, err := routes.recoverySource(ctx, workspace, view)
	if err != nil {
		return state.JobApproval{}, err
	}
	if err := workspace.prepared.ApproveLabPlan(ctx, app.LabPlanRequest{
		PlanningRequest: app.PlanningRequest{StateDir: config.StateDir, KeyFile: config.KeyFile,
			SnapshotIDs: []int64{targets[0].Snapshots[0].ID}, MaxAge: app.LabPlanMaxAge},
		Enrollment: config.LabEnrollment, RecoverySource: source,
	}, view, submission.Approval.AllowHighRisk, now); err != nil {
		return state.JobApproval{}, err
	}
	policy, err := view.Plan.Binding.PolicyDigest.MarshalText()
	if err != nil {
		return state.JobApproval{}, err
	}
	submission.Approval.IssuedAt = time.Now().UTC()
	if !submission.Approval.IssuedAt.Before(view.Plan.ExpiresAt) {
		return state.JobApproval{}, planner.ErrStalePlan
	}
	submission.Approval.ExpiresAt = view.Plan.ExpiresAt
	submission.Approval.PolicyDigest = string(policy)
	return routes.store.RecordApproval(ctx, submission)
}

func writeApprovalError(w http.ResponseWriter, r *http.Request, err error) {
	correlation := CorrelationID(r.Context())
	switch {
	case errors.Is(err, planner.ErrStalePlan), errors.Is(err, planner.ErrPlanMismatch), errors.Is(err, app.ErrStaleObservation):
		writeProblem(w, correlation, http.StatusConflict, "plan_stale")
	case errors.Is(err, preflight.ErrApproval):
		writeProblem(w, correlation, http.StatusConflict, "approval_conflict")
	case errors.Is(err, preflight.ErrPreview):
		writeProblem(w, correlation, http.StatusUnprocessableEntity, "invalid_intent")
	case errors.Is(err, preflight.ErrAuthorization):
		writeProblem(w, correlation, http.StatusForbidden, "forbidden")
	case errors.Is(err, preflight.ErrUnsafe), errors.Is(err, state.ErrUnsupportedPlatform):
		writeProblem(w, correlation, http.StatusUnprocessableEntity, "unsupported_feature")
	case errors.Is(err, app.ErrMissingObservation):
		writeProblem(w, correlation, http.StatusNotFound, "not_found")
	default:
		writeJobError(w, r, err)
	}
}
