package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/state"
)

func TestJobWorkersCancelBeforeDispatchAndPreserveUnknownApply(t *testing.T) {
	store, err := state.OpenJobStore(t.Context(), filepath.Join(t.TempDir(), "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const workspaceID = "6610337f-9f8c-46ea-beb0-f3da95a78632"
	payload := []byte(`{"revision":"rev-1"}`)
	requests := []state.JobSubmission{
		{Kind: state.JobApply}, {Kind: state.JobCompilation}, {Kind: state.JobCompilation},
	}
	for i := range requests {
		request := &requests[i]
		request.ID = fmt.Sprintf("191e0bfa-1370-4cb7-aa5a-%012x", i+1)
		request.WorkspaceID, request.Actor, request.Revision = workspaceID, "operator", "rev-1"
		request.IdempotencyKey = fmt.Sprintf("submit-%d", i)
		request.Digest, request.Payload, request.CreatedAt = sha256.Sum256(payload), payload, time.Now()
		if request.Kind == state.JobApply {
			request.Target = strings.Repeat("a", 64)
			approval := state.JobApproval{
				ID: "adb997bb-f01e-42d7-99d1-1b4e706d244b", WorkspaceID: workspaceID,
				PlanID: request.Target, PolicyDigest: strings.Repeat("b", 64), Actor: "approver",
				IssuedAt: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(time.Minute),
			}
			if _, err := store.RecordApproval(t.Context(), state.ApprovalSubmission{
				Approval: approval, IdempotencyKey: "approval", Digest: sha256.Sum256([]byte("fixture approval")),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.EnqueueApply(t.Context(), *request, state.ApplyApproval{ID: approval.ID, PolicyDigest: approval.PolicyDigest}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if _, err := store.Enqueue(t.Context(), *request); err != nil {
			t.Fatal(err)
		}
	}
	dispatched := make(chan string, len(requests))
	pool, err := NewJobWorkers(store, func(ctx context.Context, job state.JobWork) (state.JobOutcome, error) {
		dispatched <- job.ID
		if job.Kind == state.JobApply {
			<-ctx.Done()
			return state.JobOutcome{}, ctx.Err()
		}
		return state.JobOutcome{State: state.JobSucceeded, Output: `{"kind":"compilation"}`}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	canceled, err := pool.CancelJob(t.Context(), workspaceID, requests[1].ID)
	if err != nil || canceled.State != state.JobCanceled {
		t.Fatalf("queued cancellation = %+v, %v", canceled, err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	stopped := make(chan struct{})
	var failure error
	go func() {
		defer close(stopped)
		failure = pool.Run(ctx)
	}()
	defer func() {
		stop()
		<-stopped
	}()
	awaitDispatch(t, ctx, dispatched, requests[0].ID)
	if err := pool.Run(ctx); !errors.Is(err, state.ErrBusy) {
		t.Fatalf("second worker pool run returned %v", err)
	}
	cancel, err := pool.CancelJob(ctx, workspaceID, requests[0].ID)
	if err != nil || cancel.State != state.JobCancelRequested {
		t.Fatalf("running cancellation = %+v, %v", cancel, err)
	}
	awaitDispatch(t, ctx, dispatched, requests[2].ID)
	stop()
	<-stopped
	if failure != nil {
		t.Fatal(failure)
	}
	apply, err := store.Job(t.Context(), workspaceID, requests[0].ID)
	if err != nil || apply.State != state.JobNeedsIntervention || apply.ProblemCode != "outcome_unknown" {
		t.Fatalf("apply outcome = %+v, %v", apply, err)
	}
	compiled, err := store.Job(t.Context(), workspaceID, requests[2].ID)
	if err != nil || compiled.State != state.JobSucceeded || compiled.Output == "" {
		t.Fatalf("compile outcome = %+v, %v", compiled, err)
	}
}

func awaitDispatch(t *testing.T, ctx context.Context, dispatched <-chan string, want string) {
	t.Helper()
	select {
	case got := <-dispatched:
		if got != want {
			t.Fatalf("dispatched %s, want %s", got, want)
		}
	case <-ctx.Done():
		t.Fatalf("job %s was not dispatched: %v", want, ctx.Err())
	}
}
