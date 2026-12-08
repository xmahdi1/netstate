package state

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestApprovalAndApplyReplaySurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs")
	queue := openJobFixture(t, path)
	record := approvalFixture(1)
	approval, err := queue.RecordApproval(t.Context(), record)
	if err != nil || approval != record.Approval {
		t.Fatalf("approval = %+v, %v", approval, err)
	}
	replayed := record
	replayed.Approval.ID = approvalFixture(2).Approval.ID
	if got, err := queue.RecordApproval(t.Context(), replayed); err != nil || got != approval {
		t.Fatalf("replayed approval = %+v, %v", got, err)
	}
	replayed.Digest = sha256.Sum256([]byte("changed approval"))
	if _, err := queue.RecordApproval(t.Context(), replayed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("reused approval key returned %v", err)
	}
	if _, err := queue.Approval(t.Context(), otherWorkspace, approval.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace approval returned %v", err)
	}
	request := prepareApply(1, record)
	if _, err := queue.Enqueue(t.Context(), request); !errors.Is(err, ErrJobApprovalRequired) {
		t.Fatalf("unapproved apply returned %v", err)
	}
	job, err := queue.EnqueueApply(t.Context(), request, applyClaim(record))
	if err != nil || job.State != JobQueued || job.ID != request.ID {
		t.Fatalf("apply job = %+v, %v", job, err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	queue = openJobFixture(t, path)
	request.ID = jobFixture(2).ID
	claim := applyClaim(record)
	claim.PolicyDigest = strings.Repeat("c", 64)
	if got, err := queue.EnqueueApply(t.Context(), request, claim); err != nil || got != job {
		t.Fatalf("apply replay = %+v, %v", got, err)
	}
	if got, err := queue.ReplayApproval(t.Context(), record); err != nil || got.JobID != job.ID {
		t.Fatalf("approval replay = %+v, %v", got, err)
	}
	if got, err := queue.Approval(t.Context(), approval.WorkspaceID, approval.ID); err != nil || got.JobID != job.ID {
		t.Fatalf("stored approval = %+v, %v", got, err)
	}
	if got, err := queue.ClaimJob(t.Context()); err != nil || got.ID != job.ID {
		t.Fatalf("approved claim = %+v, %v", got, err)
	}
}

func TestApplyApprovalRejectsChangedOrConsumedBinding(t *testing.T) {
	queue := openJobFixture(t, filepath.Join(t.TempDir(), "jobs"))
	record := approvalFixture(1)
	expired := approvalFixture(2)
	expired.Approval.IssuedAt = time.Now().Add(-2 * time.Minute)
	expired.Approval.ExpiresAt = expired.Approval.IssuedAt.Add(time.Minute)
	for _, submission := range []ApprovalSubmission{record, expired} {
		if _, err := queue.RecordApproval(t.Context(), submission); err != nil {
			t.Fatal(err)
		}
	}
	base := prepareApply(1, record)
	for _, test := range []struct {
		name    string
		request JobSubmission
		claim   ApplyApproval
		want    error
	}{
		{"expired", prepareApply(1, expired), applyClaim(expired), ErrJobApprovalConflict},
		{"workspace", updateApply(base, func(r *JobSubmission) { r.WorkspaceID = otherWorkspace }), applyClaim(record), ErrNotFound},
		{"plan", updateApply(base, func(r *JobSubmission) { r.Target = strings.Repeat("e", 64) }), applyClaim(record), ErrJobApprovalConflict},
		{"policy", base, ApplyApproval{ID: record.Approval.ID, PolicyDigest: strings.Repeat("f", 64)}, ErrJobApprovalConflict},
	} {
		if _, err := queue.EnqueueApply(t.Context(), test.request, test.claim); !errors.Is(err, test.want) {
			t.Fatalf("%s change returned %v", test.name, err)
		}
		if _, err := queue.Job(t.Context(), test.request.WorkspaceID, base.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s change left a queued job: %v", test.name, err)
		}
	}
	if _, err := queue.EnqueueApply(t.Context(), base, applyClaim(record)); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.EnqueueApply(t.Context(), prepareApply(2, record), applyClaim(record)); !errors.Is(err, ErrJobApprovalConflict) {
		t.Fatalf("consumed approval returned %v", err)
	}
	secondApproval := approvalFixture(3)
	secondApproval.Approval.PlanID = record.Approval.PlanID
	if _, err := queue.RecordApproval(t.Context(), secondApproval); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.EnqueueApply(t.Context(), prepareApply(3, secondApproval), applyClaim(secondApproval)); !errors.Is(err, ErrJobApprovalConflict) {
		t.Fatalf("another approval dispatched the same plan: %v", err)
	}
}

func TestApprovalBindingRollsBackAndAdmitsOneJob(t *testing.T) {
	queue := openJobFixture(t, filepath.Join(t.TempDir(), "jobs"))
	record := approvalFixture(1)
	if _, err := queue.RecordApproval(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	request := prepareApply(1, record)
	execFixture(t, queue.store.db, `CREATE TRIGGER reject_event BEFORE INSERT ON job_event
		BEGIN SELECT RAISE(FAIL, 'test event failure'); END`)
	if _, err := queue.EnqueueApply(t.Context(), request, applyClaim(record)); err == nil {
		t.Fatal("apply was accepted without its event")
	}
	if approval, err := queue.Approval(t.Context(), record.Approval.WorkspaceID, record.Approval.ID); err != nil || approval.JobID != "" {
		t.Fatalf("failed admission consumed approval: %+v, %v", approval, err)
	}
	if _, err := queue.Job(t.Context(), request.WorkspaceID, request.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("job survived failed admission: %v", err)
	}
	execFixture(t, queue.store.db, "DROP TRIGGER reject_event")

	var submitters sync.WaitGroup
	results := make(chan error, 6)
	for i := range cap(results) {
		submitters.Go(func() {
			_, err := queue.EnqueueApply(t.Context(), prepareApply(i+1, record), applyClaim(record))
			results <- err
		})
	}
	submitters.Wait()
	close(results)
	admitted := 0
	for err := range results {
		if err == nil {
			admitted++
		} else if !errors.Is(err, ErrJobApprovalConflict) {
			t.Fatalf("concurrent admission returned %v", err)
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted %d jobs for one approval", admitted)
	}
}

func approvalFixture(index int) ApprovalSubmission {
	now := time.Now().UTC()
	return ApprovalSubmission{
		Approval: JobApproval{
			ID: fmt.Sprintf("7c7bf529-360f-4d3e-83c9-%012x", index), WorkspaceID: jobWorkspace,
			PlanID: fmt.Sprintf("%064x", index), PolicyDigest: strings.Repeat("b", 64), Actor: "fixture-approver",
			IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Minute),
		},
		IdempotencyKey: fmt.Sprintf("approve-%d", index), Digest: sha256.Sum256([]byte("fixture approval")),
	}
}

func prepareApply(index int, approval ApprovalSubmission) JobSubmission {
	request := jobFixture(index)
	request.Kind, request.Target = JobApply, approval.Approval.PlanID
	return request
}

func applyClaim(record ApprovalSubmission) ApplyApproval {
	return ApplyApproval{ID: record.Approval.ID, PolicyDigest: record.Approval.PolicyDigest}
}

func updateApply(request JobSubmission, update func(*JobSubmission)) JobSubmission {
	update(&request)
	return request
}
