package state

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestJobSchemaUpgradePreservesSubmission(t *testing.T) {
	dir := privateTestDirectory(t)
	db := rawDatabase(t, dir)
	execFixture(t, db, jobSchema)
	execFixture(t, db, fmt.Sprintf("PRAGMA application_id = %d", jobApplicationID))
	execFixture(t, db, "PRAGMA user_version = 1")
	request := jobFixture(1)
	at, err := timestamp(request.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, db, `INSERT INTO job (
		id, workspace_id, actor, kind, target, idempotency_key, request_digest, payload, revision, state, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, request.ID, request.WorkspaceID, request.Actor, request.Kind, request.Target,
		request.IdempotencyKey, request.Digest[:], []byte(request.Payload), request.Revision, JobQueued, at, at)
	execFixture(t, db, "INSERT INTO job_event (job_id, sequence, time, state) VALUES (?, 1, ?, ?)", request.ID, at, JobQueued)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	queue := openJobFixture(t, dir)
	replay := request
	replay.ID = jobFixture(2).ID
	job, err := queue.Enqueue(t.Context(), replay)
	if err != nil || job.ID != request.ID || job.State != JobQueued || job.ProblemCode != "" {
		t.Fatalf("replayed version 1 job = %+v, %v", job, err)
	}
	claim, err := queue.ClaimJob(t.Context())
	if err != nil || claim.ID != request.ID || string(claim.Payload) != string(request.Payload) {
		t.Fatalf("claimed version 1 job = %+v, %v", claim, err)
	}
}

func TestJobClaimHonorsWorkspaceAndWorkerLimits(t *testing.T) {
	queue := openJobFixture(t, filepath.Join(t.TempDir(), "jobs"))
	for i := 1; i <= MaxActiveJobs+2; i++ {
		request := jobFixture(i)
		if i > 2 {
			request.WorkspaceID = fmt.Sprintf("191e0bfa-1370-4cb7-aa5a-%012x", i)
		}
		if _, err := queue.Enqueue(t.Context(), request); err != nil {
			t.Fatal(err)
		}
	}
	first, err := queue.ClaimJob(t.Context())
	if err != nil || first.ID != jobFixture(1).ID || first.State != JobRunning ||
		first.Actor != jobFixture(1).Actor || string(first.Payload) != string(jobFixture(1).Payload) {
		t.Fatalf("first claim = %+v, %v", first, err)
	}
	for i := 3; i <= MaxActiveJobs+1; i++ {
		work, err := queue.ClaimJob(t.Context())
		if err != nil || work.ID != jobFixture(i).ID {
			t.Fatalf("claim %d = %+v, %v", i, work, err)
		}
	}
	if _, err := queue.ClaimJob(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claim at capacity returned %v", err)
	}
	requested, err := queue.CancelJob(t.Context(), first.WorkspaceID, first.ID)
	if err != nil || requested.State != JobCancelRequested {
		t.Fatalf("cancel request = %+v, %v", requested, err)
	}
	if _, err := queue.ClaimJob(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel request released the workspace before completion: %v", err)
	}
	if err := queue.FinishJob(t.Context(), first.WorkspaceID, first.ID, JobOutcome{State: JobCanceled}); err != nil {
		t.Fatal(err)
	}
	second, err := queue.ClaimJob(t.Context())
	if err != nil || second.ID != jobFixture(2).ID {
		t.Fatalf("workspace did not resume in queue order: %+v, %v", second, err)
	}
}

func TestRestartRetainsInterruptedApplyAndQueuedJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs")
	queue := openJobFixture(t, path)
	apply := jobFixture(1)
	apply.Kind = JobApply
	approval := approvalFixture(1)
	apply.Target = approval.Approval.PlanID
	compile := jobFixture(2)
	compile.WorkspaceID = otherWorkspace
	pending := jobFixture(3)
	if _, err := queue.RecordApproval(t.Context(), approval); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.EnqueueApply(t.Context(), apply, applyClaim(approval)); err != nil {
		t.Fatal(err)
	}
	for _, request := range []JobSubmission{compile, pending} {
		if _, err := queue.Enqueue(t.Context(), request); err != nil {
			t.Fatal(err)
		}
	}
	for _, request := range []JobSubmission{apply, compile} {
		work, err := queue.ClaimJob(t.Context())
		if err != nil || work.ID != request.ID {
			t.Fatalf("claim = %+v, %v", work, err)
		}
	}
	if err := queue.AttachRun(t.Context(), apply.WorkspaceID, apply.ID, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.CancelJob(t.Context(), apply.WorkspaceID, apply.ID); err != nil {
		t.Fatal(err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	queue = openJobFixture(t, path)
	applyJob, err := queue.EnqueueApply(t.Context(), apply, applyClaim(approval))
	if err != nil || applyJob.State != JobNeedsIntervention || applyJob.ProblemCode != "outcome_unknown" || applyJob.RunID != 7 {
		t.Fatalf("replayed interrupted apply = %+v, %v", applyJob, err)
	}
	compileJob, err := queue.Job(t.Context(), compile.WorkspaceID, compile.ID)
	if err != nil || compileJob.State != JobFailed {
		t.Fatalf("interrupted compile = %+v, %v", compileJob, err)
	}
	work, err := queue.ClaimJob(t.Context())
	if err != nil || work.ID != pending.ID {
		t.Fatalf("restart dispatched another job: %+v, %v", work, err)
	}
	events, err := queue.JobEvents(t.Context(), apply.WorkspaceID, apply.ID, 0, 25)
	want := []JobState{JobQueued, JobRunning, JobCancelRequested, JobNeedsIntervention}
	if err != nil || len(events) != len(want) {
		t.Fatalf("events = %+v, %v", events, err)
	}
	for i, event := range events {
		if event.State != want[i] || event.Sequence != int64(i+1) {
			t.Fatalf("event %d = %+v", i, event)
		}
	}
}
