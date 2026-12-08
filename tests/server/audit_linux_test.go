package server_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/api"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestWorkspaceAuditSurvivesRestart(t *testing.T) {
	const (
		approvalID     = "17a2b100-8d86-4cc7-92af-0d8a31e10ec3"
		jobID          = "e8c82fe2-9b96-4efb-922a-21434af9c253"
		otherID        = "e8c82fe2-9b96-4efb-922a-21434af9c254"
		otherWorkspace = "629718df-a67f-40f7-937b-03d756ebc25f"
	)
	fixture := setup(t)
	queueDir := filepath.Join(fixture.directory, "jobs")
	ctx := t.Context()
	queue, err := state.OpenJobStore(ctx, queueDir)
	if err != nil {
		t.Fatal(err)
	}
	defer queue.Close()
	at := time.Now().UTC().Add(-time.Second)
	approval := state.JobApproval{
		ID: approvalID, WorkspaceID: workspaceID, PlanID: strings.Repeat("a", 64),
		PolicyDigest: strings.Repeat("b", 64), Actor: "reviewer", IssuedAt: at, ExpiresAt: at.Add(time.Minute),
	}
	approved := state.ApprovalSubmission{
		Approval: approval, IdempotencyKey: "private-approval-request", Digest: sha256.Sum256([]byte("approval")),
	}
	for range 2 {
		if got, err := queue.RecordApproval(ctx, approved); err != nil || got.ID != approvalID {
			t.Fatalf("record approval: %+v, %v", got, err)
		}
	}
	submission := state.JobSubmission{
		ID: jobID, WorkspaceID: workspaceID, Actor: "operator", Kind: state.JobApply, Target: approval.PlanID,
		Revision: "rev-1", CreatedAt: time.Now().UTC(), IdempotencyKey: "private-job-request",
		Payload: []byte(`{"fixture":"private-job-payload"}`), Digest: sha256.Sum256([]byte("apply")),
	}
	claim := state.ApplyApproval{ID: approvalID, PolicyDigest: approval.PolicyDigest}
	for range 2 {
		if got, err := queue.EnqueueApply(ctx, submission, claim); err != nil || got.ID != jobID {
			t.Fatalf("enqueue apply: %+v, %v", got, err)
		}
	}
	if got, err := queue.ClaimJob(ctx); err != nil || got.ID != jobID {
		t.Fatalf("claim apply: %+v, %v", got, err)
	}
	if err := queue.AttachRun(ctx, workspaceID, jobID, 42); err != nil {
		t.Fatal(err)
	}
	if err := queue.FinishJob(ctx, workspaceID, jobID, state.JobOutcome{
		State: state.JobSucceeded, Output: `{"fixture":"private-job-output"}`,
	}); err != nil {
		t.Fatal(err)
	}
	other := submission
	other.ID, other.WorkspaceID, other.Kind, other.Actor = otherID, otherWorkspace, state.JobCompilation, "other-actor"
	if _, err := queue.Enqueue(ctx, other); err != nil {
		t.Fatal(err)
	}
	original, err := queue.AuditEvents(ctx, workspaceID, 0, 100)
	if err != nil || len(original) != 4 {
		t.Fatalf("expected one approval and three transitions: %+v, %v", original, err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}

	// Reproduce the previous schema while keeping the jobs and approvals.
	oldDB, err := sql.Open("sqlite", filepath.Join(queueDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, migrateErr := oldDB.ExecContext(ctx, `DROP TRIGGER audit_job_transition;
		DROP TRIGGER audit_job_approval; DROP VIEW job_event_audit;
		DROP TABLE audit_event; PRAGMA user_version=5`)
	if err := oldDB.Close(); err != nil {
		t.Fatal(err)
	}
	if migrateErr != nil {
		t.Fatal(migrateErr)
	}
	queue, err = state.OpenJobStore(ctx, queueDir)
	if err != nil {
		t.Fatal(err)
	}
	defer queue.Close()
	if got, err := queue.EnqueueApply(ctx, submission, claim); err != nil || got.ID != jobID {
		t.Fatalf("replayed completed job: %+v, %v", got, err)
	}

	admin, adminToken := auditIdentity("admin", workspaceID, api.Admin)
	viewer, viewerToken := auditIdentity("viewer", workspaceID, api.Viewer)
	authorizer, err := api.NewAuthorizer([]api.IdentityConfig{admin, viewer})
	if err != nil {
		t.Fatal(err)
	}
	server, err := api.NewServer(api.ServerConfig{}, authorizer)
	if err != nil {
		t.Fatal(err)
	}
	err = server.RegisterReadRoutes(ctx, fixture.service, []api.WorkspaceRevision{
		{ID: workspaceID, Name: "example-lab", Revision: "rev-1", Manifest: filepath.Join(fixture.directory, "netstate.yaml"),
			CreatedAt: at, UpdatedAt: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.RegisterJobRoutes(queue); err != nil {
		t.Fatal(err)
	}
	get := func(path, token string, status int) []byte {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("GET %s: %d, want %d", path, response.Code, status)
		}
		return response.Body.Bytes()
	}
	path := "/api/v1/workspaces/" + workspaceID + "/audit-events"
	get(path, "", http.StatusUnauthorized)
	get(path, viewerToken, http.StatusForbidden)
	get("/api/v1/workspaces/"+otherWorkspace+"/audit-events", adminToken, http.StatusNotFound)
	get(path+"?limit=0", adminToken, http.StatusBadRequest)

	var page struct {
		Items      []state.AuditEvent `json:"items"`
		NextCursor string             `json:"nextCursor"`
	}
	first := get(path+"?limit=2", adminToken, http.StatusOK)
	if err := json.Unmarshal(first, &page); err != nil || len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("first page: %s (%v)", first, err)
	}
	changing := other
	changing.ID, changing.WorkspaceID, changing.Actor = "e8c82fe2-9b96-4efb-922a-21434af9c255", workspaceID, "new-reader"
	if _, err := queue.Enqueue(ctx, changing); err != nil {
		t.Fatal(err)
	}
	events := append([]state.AuditEvent(nil), page.Items...)
	second := get(path+"?limit=2&cursor="+url.QueryEscape(page.NextCursor), adminToken, http.StatusOK)
	page.NextCursor = ""
	if err := json.Unmarshal(second, &page); err != nil || len(page.Items) != 2 || page.NextCursor != "" {
		t.Fatalf("second page: %s (%v)", second, err)
	}
	events = append(events, page.Items...)
	for i, action := range []string{"job.apply.succeeded", "job.apply.running", "job.apply.queued", "approval.created"} {
		event := events[i]
		if event.Action != action || event.ApprovalID != approvalID || event.PlanID != approval.PlanID ||
			(i < 3 && (event.JobID != jobID || event.CorrelationID != jobID || event.Actor != "operator")) ||
			event.Sequence != int64(4-i) {
			t.Fatalf("audit event %d: %+v", i, event)
		}
	}
	if events[0].Outcome != "succeeded" || events[0].RunID != 42 || events[3].Actor != "reviewer" {
		t.Fatalf("audit outcome or attribution missing: %+v", events)
	}
	for _, private := range []string{"private-job-payload", "private-job-output", "private-job-request",
		"private-approval-request", approval.PolicyDigest, adminToken, otherID, "other-actor"} {
		if bytes.Contains(first, []byte(private)) || bytes.Contains(second, []byte(private)) {
			t.Fatal("audit response included private or unrelated data")
		}
	}
}

func auditIdentity(id, workspace string, role api.Role) (api.IdentityConfig, string) {
	var secret [32]byte
	rand.Read(secret[:])
	digest := sha256.Sum256(secret[:])
	return api.IdentityConfig{ID: id, TokenDigests: []string{hex.EncodeToString(digest[:])},
		Workspaces: map[string][]api.Role{workspace: {role}}}, base64.RawURLEncoding.EncodeToString(secret[:])
}
