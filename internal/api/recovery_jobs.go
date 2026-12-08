package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

type recoveryPlanRequest struct {
	PlanID      string  `json:"planId"`
	Revision    string  `json:"revision"`
	SnapshotIDs []int64 `json:"snapshotIds"`
}

type recoveryPlanPayload struct {
	IntentDigest [32]byte               `json:"intentDigest"`
	SourcePlan   string                 `json:"sourcePlan"`
	Snapshots    []planner.PlanSnapshot `json:"snapshots"`
}

func (routes *jobRoutes) recoveryPlan(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	var request recoveryPlanRequest
	digest, ok := decodeJobRequest(w, r, &request)
	if !ok {
		return
	}
	target := r.PathValue("runId")
	if _, ok := parseRunID(target); !ok || !planDigestPattern.MatchString(request.PlanID) || !validSnapshotIDs(request.SnapshotIDs) {
		writeProblem(w, CorrelationID(r.Context()), http.StatusBadRequest, "invalid_request")
		return
	}
	routes.submit(w, r, workspace, state.JobRecoveryPlan, target, request.Revision, digest, func() (any, error) {
		if routes.plans[workspace.metadata.ID].LabEnrollment == "" || len(request.SnapshotIDs) != 1 {
			return nil, app.ErrLabApplyScope
		}
		snapshots, err := routes.selectSnapshots(r.Context(), workspace, request.SnapshotIDs)
		return recoveryPlanPayload{IntentDigest: workspace.digest, SourcePlan: request.PlanID, Snapshots: snapshots}, err
	})
}

func parseRunID(value string) (state.RunID, bool) {
	run, err := strconv.ParseInt(value, 10, 64)
	return state.RunID(run), err == nil && run > 0 && strconv.FormatInt(run, 10) == value
}

func (routes *jobRoutes) runRecoveryPlan(ctx context.Context, work state.JobWork, workspace workspaceView) (state.JobOutcome, error) {
	var payload recoveryPlanPayload
	run, ok := parseRunID(work.Target)
	if err := json.Unmarshal(work.Payload, &payload); err != nil || !ok {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "internal_error"}, nil
	}
	if work.Revision != workspace.metadata.Revision || payload.IntentDigest != workspace.digest {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "revision_conflict"}, nil
	}
	config := routes.plans[work.WorkspaceID]
	if config.LabEnrollment == "" || len(payload.Snapshots) != 1 {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "unsupported_feature"}, nil
	}
	source, _, err := routes.loadPlan(ctx, workspace, payload.SourcePlan)
	if err != nil {
		return recoveryPlanFailure(err)
	}
	view, err := workspace.prepared.IssueLabRecovery(ctx, app.LabPlanRequest{
		PlanningRequest: app.PlanningRequest{StateDir: config.StateDir, KeyFile: config.KeyFile,
			SnapshotIDs: []int64{payload.Snapshots[0].ID}},
		Enrollment: config.LabEnrollment, RecoverySource: &source,
	}, run, time.Now().UTC())
	if err != nil {
		return recoveryPlanFailure(err)
	}
	if !samePlanSnapshots(view.Plan.Binding, payload.Snapshots) {
		return recoveryPlanFailure(planner.ErrStalePlan)
	}
	return completedPlan(view)
}

func recoveryPlanFailure(err error) (state.JobOutcome, error) {
	switch {
	case errors.Is(err, execution.ErrManualRecovery), errors.Is(err, planner.ErrPlanMismatch),
		errors.Is(err, preflight.ErrIdentity), errors.Is(err, planner.ErrStalePlan), errors.Is(err, app.ErrStaleObservation):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "plan_stale"}, nil
	case errors.Is(err, execution.ErrNoRecovery), errors.Is(err, app.ErrLabApplyScope), errors.Is(err, preflight.ErrUnsafe),
		errors.Is(err, state.ErrUnsupportedPlatform):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "unsupported_feature"}, nil
	case errors.Is(err, state.ErrNotFound), errors.Is(err, app.ErrMissingObservation):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "not_found"}, nil
	case errors.Is(err, state.ErrBusy):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "workspace_locked"}, nil
	default:
		return state.JobOutcome{}, err
	}
}

func (routes *jobRoutes) recoverySource(ctx context.Context, workspace workspaceView, view app.PlanView) (*app.PlanView, error) {
	if view.Plan.Recovery == nil {
		return nil, nil
	}
	sourceID, err := view.Plan.Recovery.Plan.MarshalText()
	if err != nil {
		return nil, err
	}
	source, _, err := routes.loadPlan(ctx, workspace, string(sourceID))
	if err != nil {
		return nil, err
	}
	if source.Plan.PreviewOnly || source.Plan.Recovery != nil {
		return nil, planner.ErrPlanMismatch
	}
	return &source, nil
}
