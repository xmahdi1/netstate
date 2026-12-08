package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

// PlanWorkspace binds stored observations and their key to one workspace.
type PlanWorkspace struct {
	WorkspaceID   string
	StateDir      string
	KeyFile       string
	LabEnrollment string
}

func (s *Server) RegisterPlanRoutes(configs []PlanWorkspace) error {
	if s.jobRoutes == nil || s.jobRoutes.plans != nil {
		return ErrInvalidServerConfig
	}
	plans := make(map[string]PlanWorkspace, len(configs))
	directories := make(map[string]bool, len(configs))
	for _, config := range configs {
		if _, exists := s.readRoutes.workspaces[config.WorkspaceID]; !exists ||
			!filepath.IsAbs(config.StateDir) || !filepath.IsAbs(config.KeyFile) ||
			(config.LabEnrollment != "" && !filepath.IsAbs(config.LabEnrollment)) {
			return ErrInvalidServerConfig
		}
		directory, err := filepath.EvalSymlinks(config.StateDir)
		if err != nil {
			return ErrInvalidServerConfig
		}
		if _, exists := plans[config.WorkspaceID]; exists || directories[directory] {
			return ErrInvalidServerConfig
		}
		plans[config.WorkspaceID] = config
		directories[directory] = true
	}
	s.jobRoutes.plans = plans
	s.Handle("POST /api/v1/workspaces/{workspaceId}/plans", PlanCreate, s.readRoutes.workspace(s.jobRoutes.plan))
	s.Handle("GET /api/v1/workspaces/{workspaceId}/plans/{planId}", WorkspaceRead, s.readRoutes.workspace(s.jobRoutes.getPlan))
	s.Handle("POST /api/v1/workspaces/{workspaceId}/plans/{planId}/approvals", PlanApprove, s.readRoutes.workspace(s.jobRoutes.approvePlan))
	s.Handle("POST /api/v1/workspaces/{workspaceId}/plans/{planId}/applies", PlanApply, s.readRoutes.workspace(s.jobRoutes.applyPlan))
	s.Handle("POST /api/v1/workspaces/{workspaceId}/runs/{runId}/recovery-plans", RunRecover, s.readRoutes.workspace(s.jobRoutes.recoveryPlan))
	return nil
}

const (
	maxPlanSnapshots = 64
	maxSnapshotAge   = 900
)

type planRequest struct {
	Revision      string          `json:"revision"`
	SnapshotIDs   []int64         `json:"snapshotIds"`
	MaxAgeSeconds json.RawMessage `json:"maxAgeSeconds"`
	Mode          json.RawMessage `json:"mode"`
}

type planJobPayload struct {
	IntentDigest  [32]byte               `json:"intentDigest"`
	Snapshots     []planner.PlanSnapshot `json:"snapshots"`
	MaxAgeSeconds int                    `json:"maxAgeSeconds"`
	ForApply      bool                   `json:"forApply,omitempty"`
}

func (routes *jobRoutes) plan(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	var request planRequest
	digest, ok := decodeJobRequest(w, r, &request)
	if !ok {
		return
	}
	correlation := CorrelationID(r.Context())
	age := maxSnapshotAge
	if request.MaxAgeSeconds != nil {
		age = 0
		if err := json.Unmarshal(request.MaxAgeSeconds, &age); err != nil || age < 1 || age > maxSnapshotAge {
			writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	if !validSnapshotIDs(request.SnapshotIDs) {
		writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
		return
	}
	mode := "preview"
	if request.Mode != nil {
		if err := json.Unmarshal(request.Mode, &mode); err != nil || (mode != "preview" && mode != "for-apply") {
			writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	routes.submit(w, r, workspace, state.JobPlan, "", request.Revision, digest, func() (any, error) {
		forApply := mode == "for-apply"
		if forApply && (routes.plans[workspace.metadata.ID].LabEnrollment == "" || len(request.SnapshotIDs) != 1) {
			return nil, app.ErrLabApplyScope
		}
		snapshots, err := routes.selectSnapshots(r.Context(), workspace, request.SnapshotIDs)
		return planJobPayload{IntentDigest: workspace.digest, Snapshots: snapshots, MaxAgeSeconds: age, ForApply: forApply}, err
	})
}

func (routes *jobRoutes) selectSnapshots(ctx context.Context, workspace workspaceView, ids []int64) ([]planner.PlanSnapshot, error) {
	config, exists := routes.plans[workspace.metadata.ID]
	if !exists {
		return nil, ErrInvalidServerConfig
	}
	store, err := state.OpenReadOnly(ctx, config.StateDir, workspace.metadata.Name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrInvalidServerConfig
	}
	if err != nil {
		return nil, err
	}
	defer store.Close()
	snapshots := make([]planner.PlanSnapshot, 0, len(ids))
	for _, id := range ids {
		snapshot, err := store.Snapshot(ctx, id)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, planner.SnapshotBinding(id, snapshot))
	}
	return snapshots, nil
}

func validSnapshotIDs(ids []int64) bool {
	if len(ids) == 0 || len(ids) > maxPlanSnapshots {
		return false
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (routes *jobRoutes) runPlan(ctx context.Context, work state.JobWork, workspace workspaceView) (state.JobOutcome, error) {
	var payload planJobPayload
	if err := json.Unmarshal(work.Payload, &payload); err != nil {
		return state.JobOutcome{}, err
	}
	if work.Revision != workspace.metadata.Revision || payload.IntentDigest != workspace.digest {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "revision_conflict"}, nil
	}
	config, exists := routes.plans[work.WorkspaceID]
	if !exists {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "not_found"}, nil
	}
	ids := make([]int64, 0, len(payload.Snapshots))
	for _, snapshot := range payload.Snapshots {
		ids = append(ids, snapshot.ID)
	}
	request := app.PlanningRequest{
		StateDir: config.StateDir, KeyFile: config.KeyFile, SnapshotIDs: ids,
		MaxAge: time.Duration(payload.MaxAgeSeconds) * time.Second,
	}
	now := time.Now().UTC()
	var view app.PlanView
	var err error
	if payload.ForApply {
		if config.LabEnrollment == "" {
			return state.JobOutcome{State: state.JobFailed, ProblemCode: "unsupported_feature"}, nil
		}
		view, err = workspace.prepared.IssueLabPlan(ctx, app.LabPlanRequest{PlanningRequest: request, Enrollment: config.LabEnrollment}, now)
	} else {
		view, err = workspace.prepared.PreviewPlan(ctx, request, now)
	}
	switch {
	case errors.Is(err, app.ErrMissingObservation):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "not_found"}, nil
	case errors.Is(err, app.ErrStaleObservation), errors.Is(err, planner.ErrStalePlan):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "plan_stale"}, nil
	case errors.Is(err, state.ErrBusy):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "workspace_locked"}, nil
	case errors.Is(err, app.ErrLabApplyScope), errors.Is(err, preflight.ErrUnsafe), errors.Is(err, state.ErrUnsupportedPlatform):
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "unsupported_feature"}, nil
	case err != nil:
		return state.JobOutcome{}, err
	}
	if !samePlanSnapshots(view.Plan.Binding, payload.Snapshots) {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "plan_stale"}, nil
	}
	return completedPlan(view)
}

func completedPlan(view app.PlanView) (state.JobOutcome, error) {
	data, err := json.Marshal(view)
	if err != nil {
		return state.JobOutcome{}, err
	}
	id, err := view.ID.MarshalText()
	if err != nil {
		return state.JobOutcome{}, err
	}
	return state.JobOutcome{State: state.JobSucceeded, Output: string(data), PlanID: string(id)}, nil
}

func samePlanSnapshots(binding planner.PlanBinding, requested []planner.PlanSnapshot) bool {
	expected := make(map[int64]planner.PlanSnapshot, len(requested))
	for _, snapshot := range requested {
		expected[snapshot.ID] = snapshot
	}
	for _, target := range binding.Targets {
		for _, snapshot := range target.Snapshots {
			original, exists := expected[snapshot.ID]
			if !exists || snapshot.Device != original.Device || snapshot.Digest != original.Digest ||
				!snapshot.CapturedAt.Equal(original.CapturedAt) {
				return false
			}
			delete(expected, snapshot.ID)
		}
	}
	return len(expected) == 0
}

var planDigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (routes *jobRoutes) getPlan(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	id := r.PathValue("planId")
	if !planDigestPattern.MatchString(id) {
		writeProblem(w, CorrelationID(r.Context()), http.StatusBadRequest, "invalid_request")
		return
	}
	view, _, err := routes.loadPlan(r.Context(), workspace, id)
	if err != nil {
		writeJobError(w, r, err)
		return
	}
	view.Expired = !time.Now().Before(view.Plan.ExpiresAt)
	writeJSON(w, view)
}

func (routes *jobRoutes) loadPlan(ctx context.Context, workspace workspaceView, id string) (app.PlanView, string, error) {
	data, revision, err := routes.store.PlanPreview(ctx, workspace.metadata.ID, id)
	if err != nil {
		return app.PlanView{}, "", err
	}
	var view app.PlanView
	err = json.Unmarshal([]byte(data), &view)
	if err != nil {
		return app.PlanView{}, "", err
	}
	encodedID, err := view.ID.MarshalText()
	if err != nil || string(encodedID) != id || view.Plan.Binding.Workspace.Name != workspace.metadata.Name {
		return app.PlanView{}, "", state.ErrCorrupt
	}
	return view, revision, nil
}
