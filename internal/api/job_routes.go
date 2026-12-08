package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/state"
)

type jobRoutes struct {
	*readRoutes
	store      *state.JobStore
	authorizer *Authorizer
	plans      map[string]PlanWorkspace
}

var idempotencyKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// RegisterJobRoutes mounts the job API and returns the workers to run alongside
// the server. The operator owns the queue and closes it after workers stop.
func (s *Server) RegisterJobRoutes(store *state.JobStore) (*app.JobWorkers, error) {
	if s.readRoutes == nil || s.jobRoutes != nil || store == nil {
		return nil, ErrInvalidServerConfig
	}
	routes := &jobRoutes{readRoutes: s.readRoutes, store: store, authorizer: s.authorizer}
	workers, err := app.NewJobWorkers(store, routes.runJob)
	if err != nil {
		return nil, err
	}
	s.Handle("POST /api/v1/workspaces/{workspaceId}/compilations", WorkspaceRead, routes.workspace(routes.compile))
	s.Handle("GET /api/v1/workspaces/{workspaceId}/jobs/{jobId}", WorkspaceRead, routes.workspace(routes.getJob))
	s.Handle("GET /api/v1/workspaces/{workspaceId}/jobs/{jobId}/events", WorkspaceRead, routes.workspace(routes.getJobEvents))
	s.Handle("GET /api/v1/workspaces/{workspaceId}/audit-events", AuditRead, routes.workspace(routes.listAuditEvents))
	s.jobRoutes = routes
	return workers, nil
}

func decodeJobRequest(w http.ResponseWriter, r *http.Request, request any) ([32]byte, bool) {
	var body bytes.Buffer
	if r.Body != nil {
		r.Body = io.NopCloser(io.TeeReader(r.Body, &body))
	}
	if !DecodeRequest(w, r, request) {
		return [32]byte{}, false
	}
	return sha256.Sum256(body.Bytes()), true
}

func (routes *jobRoutes) submit(w http.ResponseWriter, r *http.Request, workspace workspaceView,
	kind state.JobKind, target, revision string, digest [32]byte, prepare func() (any, error)) {
	correlation := CorrelationID(r.Context())
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !idempotencyKeyPattern.MatchString(keys[0]) || !revisionPattern.MatchString(revision) {
		writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	request := state.JobSubmission{
		ID: correlation, WorkspaceID: workspace.metadata.ID, Actor: principal.ID(),
		Kind: kind, Target: target, IdempotencyKey: keys[0], Digest: digest, Revision: revision, CreatedAt: time.Now(),
	}
	job, err := routes.store.Replay(r.Context(), request)
	switch {
	case err == nil:
		writeAcceptedJob(w, r, job)
		return
	case !errors.Is(err, state.ErrNotFound):
		writeJobError(w, r, err)
		return
	case revision != workspace.metadata.Revision:
		writeProblem(w, correlation, http.StatusConflict, "revision_conflict")
		return
	case !workspace.validation.Valid:
		writeProblemDetails(w, correlation, http.StatusUnprocessableEntity, "invalid_intent", workspace.validation.Diagnostics)
		return
	}
	payload, err := prepare()
	if err != nil {
		writeJobError(w, r, err)
		return
	}
	request.Payload, err = json.Marshal(payload)
	if err == nil {
		job, err = routes.store.Enqueue(r.Context(), request)
	}
	if err != nil {
		writeJobError(w, r, err)
		return
	}
	writeAcceptedJob(w, r, job)
}

func (routes *jobRoutes) actorAllows(actor, workspaceID string, permission Permission) bool {
	for _, credential := range routes.authorizer.credentials {
		if credential.principal.ID() == actor {
			return credential.principal.Allows(permission, workspaceID)
		}
	}
	return false
}

func (routes *jobRoutes) runJob(ctx context.Context, work state.JobWork) (state.JobOutcome, error) {
	var permission Permission
	switch work.Kind {
	case state.JobCompilation:
		permission = WorkspaceRead
	case state.JobPlan:
		permission = PlanCreate
	case state.JobApply:
		permission = PlanApply
	case state.JobRecoveryPlan:
		permission = RunRecover
	default:
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "internal_error"}, nil
	}
	if !routes.actorAllows(work.Actor, work.WorkspaceID, permission) {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "forbidden"}, nil
	}
	workspace, ok := routes.workspaces[work.WorkspaceID]
	if !ok {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "not_found"}, nil
	}
	switch work.Kind {
	case state.JobApply:
		return routes.runApply(ctx, work, workspace)
	case state.JobRecoveryPlan:
		return routes.runRecoveryPlan(ctx, work, workspace)
	case state.JobPlan:
		return routes.runPlan(ctx, work, workspace)
	default:
		return compileJob(ctx, work, workspace)
	}
}

type jobResult struct {
	Kind   state.JobKind   `json:"kind"`
	Output json.RawMessage `json:"output"`
}

type jobView struct {
	ID          string         `json:"id"`
	WorkspaceID string         `json:"workspaceId"`
	Kind        state.JobKind  `json:"kind"`
	State       state.JobState `json:"state"`
	Revision    string         `json:"revision,omitempty"`
	CreatedAt   time.Time      `json:"createdAt"`
	UpdatedAt   time.Time      `json:"updatedAt"`
	RunID       state.RunID    `json:"runId,omitempty"`
	Result      *jobResult     `json:"result,omitempty"`
	Problem     *problem       `json:"problem,omitempty"`
}

func viewJob(ctx context.Context, job state.Job) jobView {
	view := jobView{ID: job.ID, WorkspaceID: job.WorkspaceID, Kind: job.Kind, State: job.State, Revision: job.Revision,
		CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt, RunID: job.RunID}
	if job.Output != "" {
		view.Result = &jobResult{Kind: job.Kind, Output: json.RawMessage(job.Output)}
	}
	if job.ProblemCode != "" {
		status := jobProblemStatus(job.ProblemCode)
		view.Problem = &problem{Code: job.ProblemCode, Type: "urn:netstate:problem:" + job.ProblemCode,
			Title: http.StatusText(status), Status: status, CorrelationID: CorrelationID(ctx)}
	}
	return view
}

func jobProblemStatus(code string) int {
	switch code {
	case "forbidden", "approval_required":
		return http.StatusForbidden
	case "not_found":
		return http.StatusNotFound
	case "revision_conflict", "plan_stale", "approval_conflict", "workspace_locked", "outcome_unknown", "recovery_required":
		return http.StatusConflict
	case "invalid_intent", "unsupported_feature":
		return http.StatusUnprocessableEntity
	case "transport_unavailable":
		return http.StatusServiceUnavailable
	case "job_timed_out":
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

func writeAcceptedJob(w http.ResponseWriter, r *http.Request, job state.Job) {
	w.Header().Set("Location", "/api/v1/workspaces/"+job.WorkspaceID+"/jobs/"+job.ID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(viewJob(r.Context(), job))
}

func (routes *jobRoutes) getJob(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	id := r.PathValue("jobId")
	if !validWorkspaceID(id) {
		writeProblem(w, CorrelationID(r.Context()), http.StatusBadRequest, "invalid_request")
		return
	}
	job, err := routes.store.Job(r.Context(), workspace.metadata.ID, id)
	if err != nil {
		writeJobError(w, r, err)
		return
	}
	writeJSON(w, viewJob(r.Context(), job))
}

type jobEventView struct {
	Sequence int64          `json:"sequence"`
	Time     time.Time      `json:"time"`
	State    state.JobState `json:"state"`
}

func (routes *jobRoutes) getJobEvents(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	id := r.PathValue("jobId")
	if !validWorkspaceID(id) {
		writeProblem(w, CorrelationID(r.Context()), http.StatusBadRequest, "invalid_request")
		return
	}
	// Each job has a small, bounded sequence of state transitions.
	events, err := routes.store.JobEvents(r.Context(), workspace.metadata.ID, id, 0, 100)
	if err != nil {
		writeJobError(w, r, err)
		return
	}
	items := make([]jobEventView, 0, len(events))
	for _, event := range events {
		items = append(items, jobEventView(event))
	}
	writePage(w, r, items, routes.cursorKey, "")
}

func writeJobError(w http.ResponseWriter, r *http.Request, err error) {
	correlation := CorrelationID(r.Context())
	switch {
	case errors.Is(err, state.ErrJobQueueFull):
		writeRateLimit(w, correlation, time.Second)
	case errors.Is(err, state.ErrIdempotencyConflict):
		writeProblem(w, correlation, http.StatusConflict, "idempotency_conflict")
	case errors.Is(err, state.ErrJobApprovalConflict):
		writeProblem(w, correlation, http.StatusConflict, "approval_conflict")
	case errors.Is(err, state.ErrJobApprovalRequired):
		writeProblem(w, correlation, http.StatusForbidden, "approval_required")
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, correlation, http.StatusNotFound, "not_found")
	case errors.Is(err, app.ErrLabApplyScope):
		writeProblem(w, correlation, http.StatusUnprocessableEntity, "unsupported_feature")
	case errors.Is(err, state.ErrBusy), errors.Is(err, ErrInvalidServerConfig):
		writeProblem(w, correlation, http.StatusServiceUnavailable, "not_ready")
	default:
		writeProblem(w, correlation, http.StatusInternalServerError, "internal_error")
	}
}
