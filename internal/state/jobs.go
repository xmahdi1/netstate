package state

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

const maxQueuedJobs = 128

var (
	ErrJobQueueFull        = errors.New("job queue is full")
	ErrIdempotencyConflict = errors.New("idempotency key already used with a different request")
	jobUUID                = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	jobKey                 = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	jobRef                 = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	planIDPattern          = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type JobKind string

const (
	JobCompilation    JobKind = "compilation"
	JobDiscovery      JobKind = "discovery"
	JobPlan           JobKind = "plan"
	JobDriftCheck     JobKind = "drift_check"
	JobApply          JobKind = "apply"
	JobVerification   JobKind = "verification"
	JobRecoveryPlan   JobKind = "recovery_plan"
	JobReconciliation JobKind = "reconciliation"
)

type JobState string

const (
	JobQueued            JobState = "queued"
	JobRunning           JobState = "running"
	JobCancelRequested   JobState = "cancel_requested"
	JobCanceled          JobState = "canceled"
	JobSucceeded         JobState = "succeeded"
	JobFailed            JobState = "failed"
	JobNeedsIntervention JobState = "needs_intervention"
)

// JobSubmission is built by the server from an authenticated request.
// Payload holds validated job options. Digest covers the original request bytes.
type JobSubmission struct {
	ID             string
	WorkspaceID    string
	Actor          string
	Kind           JobKind
	Target         string
	IdempotencyKey string
	Digest         Digest
	Payload        json.RawMessage
	Revision       string
	CreatedAt      time.Time
}

type Job struct {
	ID          string
	WorkspaceID string
	Kind        JobKind
	State       JobState
	Revision    string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Output      string
	ProblemCode string
	RunID       RunID
}

type JobEvent struct {
	Sequence int64
	Time     time.Time
	State    JobState
}

// JobStore owns the single writer lock on a dedicated server queue directory.
// Application operations can open their workspace state independently.
type JobStore struct {
	store *Store
}

func OpenJobStore(ctx context.Context, path string) (*JobStore, error) {
	store, err := openLockedDatabase(ctx, path, false, true, false, prepareJobSchema)
	if err != nil {
		return nil, err
	}
	return &JobStore{store: store}, nil
}

func (s *JobStore) Close() error { return s.store.Close() }

// Enqueue returns the existing job on an exact replay, even when the queue is
// full. New jobs and their first event are committed together.
func (s *JobStore) Enqueue(ctx context.Context, request JobSubmission) (Job, error) {
	if request.Kind == JobApply {
		return Job{}, ErrJobApprovalRequired
	}
	return s.enqueue(ctx, request, ApplyApproval{})
}

// EnqueueApply consumes an exact approval in the transaction that creates the
// job. A rejected or rolled-back admission leaves the approval available.
func (s *JobStore) EnqueueApply(ctx context.Context, request JobSubmission, approval ApplyApproval) (Job, error) {
	if request.Kind != JobApply || !validJobUUID(approval.ID) ||
		!planIDPattern.MatchString(request.Target) || !planIDPattern.MatchString(approval.PolicyDigest) {
		return Job{}, ErrInvalidRecord
	}
	return s.enqueue(ctx, request, approval)
}

func (s *JobStore) enqueue(ctx context.Context, request JobSubmission, approval ApplyApproval) (Job, error) {
	at, err := timestamp(request.CreatedAt)
	if err != nil || !request.valid() {
		return Job{}, ErrInvalidRecord
	}
	var result Job
	err = s.store.Update(ctx, func(w *Write) error {
		existing, err := replayJob(ctx, w.tx, request)
		switch {
		case err == nil:
			if approval.ID != "" {
				record, err := w.approval(request.WorkspaceID, approval.ID)
				if err != nil {
					return err
				}
				if record.JobID != existing.ID {
					return ErrJobApprovalConflict
				}
			}
			result = existing
			return nil
		case !errors.Is(err, ErrNotFound):
			return err
		}
		var queued int
		if err := w.tx.QueryRowContext(ctx, "SELECT count(*) FROM job WHERE state = 'queued'").Scan(&queued); err != nil {
			return err
		}
		if queued >= maxQueuedJobs {
			return ErrJobQueueFull
		}
		if _, err := w.tx.ExecContext(ctx, `INSERT INTO job (
			id, workspace_id, actor, kind, target, idempotency_key, request_digest, payload, revision, state, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, request.ID, request.WorkspaceID, request.Actor,
			request.Kind, request.Target, request.IdempotencyKey, request.Digest[:], []byte(request.Payload), request.Revision,
			JobQueued, at, at); err != nil {
			return err
		}
		if approval.ID != "" {
			if err := w.bindApproval(request, approval); err != nil {
				return err
			}
		}
		if _, err := w.tx.ExecContext(ctx, "INSERT INTO job_event (job_id, sequence, time, state) VALUES (?, 1, ?, ?)",
			request.ID, at, JobQueued); err != nil {
			return err
		}
		result = Job{ID: request.ID, WorkspaceID: request.WorkspaceID, Kind: request.Kind, State: JobQueued,
			Revision: request.Revision, CreatedAt: request.CreatedAt.UTC(), UpdatedAt: request.CreatedAt.UTC()}
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return result, nil
}

// Replay finds an earlier submission before validating a new job against the
// current revision. Enqueue also checks the key within its write transaction.
func (s *JobStore) Replay(ctx context.Context, request JobSubmission) (Job, error) {
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	return replayJob(ctx, s.store.db, request)
}

type jobQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func replayJob(ctx context.Context, db jobQueryer, request JobSubmission) (Job, error) {
	var digest []byte
	row := db.QueryRowContext(ctx, `SELECT `+jobColumns+`, request_digest FROM job
		WHERE workspace_id = ? AND actor = ? AND kind = ? AND target = ? AND idempotency_key = ?`,
		request.WorkspaceID, request.Actor, request.Kind, request.Target, request.IdempotencyKey)
	job, err := scanJob(row, &digest)
	if err != nil {
		return Job{}, err
	}
	if !bytes.Equal(digest, request.Digest[:]) {
		return Job{}, ErrIdempotencyConflict
	}
	return job, nil
}

func (request JobSubmission) valid() bool {
	if !validJobUUID(request.ID) || !validJobUUID(request.WorkspaceID) || !jobRef.MatchString(request.Actor) ||
		!jobKey.MatchString(request.IdempotencyKey) || (request.Target != "" && !jobRef.MatchString(request.Target)) ||
		(request.Revision != "" && !jobRef.MatchString(request.Revision)) || request.Digest == (Digest{}) ||
		len(request.Payload) > 1<<20 || !bytes.HasPrefix(bytes.TrimSpace(request.Payload), []byte("{")) || !json.Valid(request.Payload) {
		return false
	}
	switch request.Kind {
	case JobCompilation, JobDiscovery, JobPlan, JobDriftCheck, JobApply, JobVerification, JobRecoveryPlan, JobReconciliation:
		return true
	default:
		return false
	}
}

func validJobUUID(id string) bool {
	return jobUUID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

const jobColumns = "id, workspace_id, kind, state, revision, created_at, updated_at, output, problem_code, run_id"

func scanJob(row interface{ Scan(...any) error }, extra ...any) (Job, error) {
	var job Job
	var created, updated string
	args := []any{&job.ID, &job.WorkspaceID, &job.Kind, &job.State, &job.Revision, &created, &updated,
		&job.Output, &job.ProblemCode, &job.RunID}
	if err := row.Scan(append(args, extra...)...); err != nil {
		return Job{}, classify(err)
	}
	job.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	job.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	if job.CreatedAt.IsZero() || job.UpdatedAt.IsZero() {
		return Job{}, ErrCorrupt
	}
	return job, nil
}

func (s *JobStore) Job(ctx context.Context, workspaceID, id string) (Job, error) {
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	return scanJob(s.store.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM job WHERE workspace_id = ? AND id = ?", workspaceID, id))
}

// PlanPreview returns an immutable review published by a successful plan job.
func (s *JobStore) PlanPreview(ctx context.Context, workspaceID, id string) (output, revision string, err error) {
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	err = s.store.db.QueryRowContext(ctx, `SELECT output, revision FROM job WHERE workspace_id = ? AND plan_id = ?
		AND kind IN ('plan', 'recovery_plan') AND state = 'succeeded' AND plan_id <> '' LIMIT 1`,
		workspaceID, id).Scan(&output, &revision)
	return output, revision, classify(err)
}

// JobEvents reads an ordered page after the supplied sequence. A cursor past
// an existing job's last event returns an empty page.
func (s *JobStore) JobEvents(ctx context.Context, workspaceID, id string, after int64, limit int) ([]JobEvent, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, ErrInvalidRecord
	}
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	var present bool
	if err := s.store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM job WHERE workspace_id = ? AND id = ?)",
		workspaceID, id).Scan(&present); err != nil {
		return nil, classify(err)
	}
	if !present {
		return nil, ErrNotFound
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT e.sequence, e.time, e.state FROM job_event AS e
		JOIN job AS j ON j.id = e.job_id WHERE j.workspace_id = ? AND j.id = ? AND e.sequence > ?
		ORDER BY e.sequence LIMIT ?`, workspaceID, id, after, limit)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	events := make([]JobEvent, 0)
	for rows.Next() {
		var event JobEvent
		var at string
		if err := rows.Scan(&event.Sequence, &at, &event.State); err != nil {
			return nil, classify(err)
		}
		event.Time, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, ErrCorrupt
		}
		events = append(events, event)
	}
	return events, classify(rows.Err())
}
