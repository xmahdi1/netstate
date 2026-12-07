package state

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const (
	jobWorkspace   = "6610337f-9f8c-46ea-beb0-f3da95a78632"
	otherWorkspace = "ac21fc8c-ae34-4d6c-a714-1ba54d4e5e89"
)

func TestQueuedJobSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs")
	store := openJobFixture(t, path)
	request := jobFixture(1)
	job, err := store.Enqueue(t.Context(), request)
	if err != nil || job.ID != request.ID || job.State != JobQueued || !job.CreatedAt.Equal(request.CreatedAt) ||
		job.CreatedAt != job.UpdatedAt || job.Revision != request.Revision {
		t.Fatalf("queued job = %+v, %v", job, err)
	}
	if second, err := OpenJobStore(t.Context(), path); !errors.Is(err, ErrBusy) {
		if second != nil {
			_ = second.Close()
		}
		t.Fatalf("second queue writer returned %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if workspace, err := Open(t.Context(), path, "lab"); !errors.Is(err, ErrForeignDatabase) {
		if workspace != nil {
			_ = workspace.Close()
		}
		t.Fatalf("workspace opened queue database: %v", err)
	}
	store = openJobFixture(t, path)
	replay := request
	replay.ID = jobFixture(2).ID
	replay.CreatedAt = request.CreatedAt.Add(time.Minute)
	if got, err := store.Enqueue(t.Context(), replay); err != nil || got != job {
		t.Fatalf("replayed job = %+v, %v", got, err)
	}
	replay.Digest = sha256.Sum256([]byte("different request"))
	if _, err := store.Enqueue(t.Context(), replay); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed request returned %v", err)
	}
	if got, err := store.Job(t.Context(), jobWorkspace, request.ID); err != nil || got != job {
		t.Fatalf("stored job = %+v, %v", got, err)
	}
	if _, err := store.Job(t.Context(), otherWorkspace, request.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace lookup returned %v", err)
	}
	events, err := store.JobEvents(t.Context(), jobWorkspace, request.ID, 0, 25)
	if err != nil || len(events) != 1 || events[0] != (JobEvent{Sequence: 1, State: JobQueued, Time: job.CreatedAt}) {
		t.Fatalf("initial events = %+v, %v", events, err)
	}
	events, err = store.JobEvents(t.Context(), jobWorkspace, request.ID, 1, 25)
	if err != nil || events == nil || len(events) != 0 {
		t.Fatalf("page beyond initial event = %+v, %v", events, err)
	}
	if _, err := store.JobEvents(t.Context(), otherWorkspace, request.ID, 0, 25); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace events returned %v", err)
	}
}

func TestJobSubmissionScopes(t *testing.T) {
	store := openJobFixture(t, filepath.Join(t.TempDir(), "jobs"))
	original := jobFixture(1)
	if _, err := store.Enqueue(t.Context(), original); err != nil {
		t.Fatal(err)
	}
	changes := []func(*JobSubmission){
		func(r *JobSubmission) { r.WorkspaceID = otherWorkspace },
		func(r *JobSubmission) { r.Actor = "another-user" },
		func(r *JobSubmission) { r.Kind = JobDiscovery },
		func(r *JobSubmission) { r.Target = "another-target" },
	}
	for i, change := range changes {
		request := original
		request.ID = jobFixture(i + 2).ID
		request.Digest = sha256.Sum256([]byte("different request"))
		change(&request)
		if job, err := store.Enqueue(t.Context(), request); err != nil || job.ID != request.ID {
			t.Fatalf("scope %d returned %+v, %v", i, job, err)
		}
	}
}

func TestConcurrentJobSubmissionAndCapacity(t *testing.T) {
	store := openJobFixture(t, filepath.Join(t.TempDir(), "jobs"))
	for i := 1; i < maxQueuedJobs-1; i++ {
		if _, err := store.Enqueue(t.Context(), jobFixture(i)); err != nil {
			t.Fatal(err)
		}
	}
	const submitters = 8
	type outcome struct {
		job Job
		err error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, submitters)
	var group sync.WaitGroup
	for i := range submitters {
		group.Go(func() {
			<-start
			request := jobFixture(maxQueuedJobs + i)
			request.IdempotencyKey = "same-key"
			job, err := store.Enqueue(t.Context(), request)
			outcomes <- outcome{job, err}
		})
	}
	close(start)
	group.Wait()
	close(outcomes)
	var first Job
	for result := range outcomes {
		if result.err != nil || result.job.ID == "" {
			t.Fatalf("concurrent replay = %+v, %v", result.job, result.err)
		}
		if first.ID == "" {
			first = result.job
		} else if result.job != first {
			t.Fatalf("concurrent replay created another job: %+v", result.job)
		}
	}
	admissions := make(chan error, submitters)
	for i := range submitters {
		group.Go(func() {
			_, err := store.Enqueue(t.Context(), jobFixture(maxQueuedJobs+submitters+i))
			admissions <- err
		})
	}
	group.Wait()
	close(admissions)
	admitted := 0
	for err := range admissions {
		if err == nil {
			admitted++
		} else if !errors.Is(err, ErrJobQueueFull) {
			t.Fatalf("concurrent job admission returned %v", err)
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted %d jobs with one slot available", admitted)
	}
	if _, err := store.Enqueue(t.Context(), jobFixture(maxQueuedJobs+2*submitters)); !errors.Is(err, ErrJobQueueFull) {
		t.Fatalf("full queue returned %v", err)
	}
	if job, err := store.Enqueue(t.Context(), jobFixture(1)); err != nil || job.ID != jobFixture(1).ID {
		t.Fatalf("replay against a full queue = %+v, %v", job, err)
	}
}

func TestJobAndInitialEventCommitTogether(t *testing.T) {
	store := openJobFixture(t, filepath.Join(t.TempDir(), "jobs"))
	_, err := store.store.db.ExecContext(t.Context(), `CREATE TRIGGER reject_event BEFORE INSERT ON job_event
		BEGIN SELECT RAISE(FAIL, 'test event failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	request := jobFixture(1)
	if _, err := store.Enqueue(t.Context(), request); err == nil {
		t.Fatal("queue accepted a job without an event")
	}
	if _, err := store.Job(t.Context(), request.WorkspaceID, request.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("job survived failed event insert: %v", err)
	}
	if _, err := store.store.db.ExecContext(t.Context(), "DROP TRIGGER reject_event"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enqueue(t.Context(), request); err != nil {
		t.Fatalf("retry after transaction rollback: %v", err)
	}
}

func openJobFixture(t *testing.T, path string) *JobStore {
	t.Helper()
	store, err := OpenJobStore(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func jobFixture(index int) JobSubmission {
	payload := []byte(`{"revision":"rev-1"}`)
	return JobSubmission{
		ID: fmt.Sprintf("191e0bfa-1370-4cb7-aa5a-%012x", index), WorkspaceID: jobWorkspace,
		Actor: "test-user", Kind: JobCompilation, IdempotencyKey: fmt.Sprintf("compile-%d", index),
		Digest: sha256.Sum256(payload), Payload: payload, Revision: "rev-1",
		CreatedAt: time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC),
	}
}
