package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const MaxActiveJobs = 4

type JobWork struct {
	Job
	Actor   string
	Target  string
	Payload json.RawMessage
}

// JobOutcome holds a redacted application result and a stable problem code.
type JobOutcome struct {
	State       JobState
	Output      string
	ProblemCode string
	RunID       RunID
	PlanID      string
}

// ClaimJob records the earliest available job as running before handing off
// work. Jobs in an active workspace wait while other workspaces can proceed.
func (s *JobStore) ClaimJob(ctx context.Context) (JobWork, error) {
	var work JobWork
	err := s.store.Update(ctx, func(w *Write) error {
		var payload []byte
		row := w.tx.QueryRowContext(ctx, `SELECT `+jobColumns+`, actor, target, payload FROM job AS candidate
			WHERE state = 'queued'
			AND (kind <> 'apply' OR EXISTS (
				SELECT 1 FROM job_approval AS approval
				WHERE approval.job_id = candidate.id AND approval.workspace_id = candidate.workspace_id
			))
			AND (SELECT count(*) FROM job WHERE state IN ('running', 'cancel_requested')) < ?
			AND NOT EXISTS (
				SELECT 1 FROM job AS active WHERE active.workspace_id = candidate.workspace_id
				AND active.state IN ('running', 'cancel_requested')
			)
			ORDER BY position LIMIT 1`, MaxActiveJobs)
		job, err := scanJob(row, &work.Actor, &work.Target, &payload)
		if err != nil {
			return err
		}
		work.Payload = payload
		work.Job, err = transitionJob(w, job, JobOutcome{State: JobRunning})
		return err
	})
	if err != nil {
		return JobWork{}, err
	}
	return work, nil
}

// CancelJob cancels queued jobs immediately and asks the worker to stop a
// running job at a safe boundary. Repeated cancellation retains the same state.
func (s *JobStore) CancelJob(ctx context.Context, workspaceID, id string) (Job, error) {
	var job Job
	err := s.store.Update(ctx, func(w *Write) error {
		var err error
		job, err = w.job(workspaceID, id)
		if err != nil {
			return err
		}
		switch job.State {
		case JobQueued:
			job, err = transitionJob(w, job, JobOutcome{State: JobCanceled})
		case JobRunning:
			job, err = transitionJob(w, job, JobOutcome{State: JobCancelRequested})
		case JobCancelRequested, JobCanceled:
		default:
			return ErrConflict
		}
		return err
	})
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s *JobStore) FinishJob(ctx context.Context, workspaceID, id string, outcome JobOutcome) error {
	if !outcome.valid() {
		return ErrInvalidRecord
	}
	return s.store.Update(ctx, func(w *Write) error {
		job, err := w.job(workspaceID, id)
		if err != nil {
			return err
		}
		producesPlan := job.Kind == JobPlan || job.Kind == JobRecoveryPlan
		if (outcome.PlanID != "") != (producesPlan && outcome.State == JobSucceeded) {
			return ErrInvalidRecord
		}
		switch {
		case job.State == JobCancelRequested:
		case job.State == JobRunning && outcome.State != JobCanceled:
		default:
			return ErrConflict
		}
		_, err = transitionJob(w, job, outcome)
		return err
	})
}

// AttachRun records the execution journal before the worker dispatches writes.
func (s *JobStore) AttachRun(ctx context.Context, workspaceID, id string, run RunID) error {
	if run <= 0 {
		return ErrInvalidRecord
	}
	return s.store.Update(ctx, func(w *Write) error {
		result, err := w.tx.ExecContext(ctx, `UPDATE job SET run_id = ? WHERE workspace_id = ? AND id = ?
			AND kind = 'apply' AND state = 'running' AND (run_id = 0 OR run_id = ?)`, run, workspaceID, id, run)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrConflict
		}
		return nil
	})
}

func (outcome JobOutcome) valid() bool {
	if outcome.RunID < 0 || (outcome.Output != "" && !json.Valid([]byte(outcome.Output))) ||
		(outcome.PlanID != "" && !planIDPattern.MatchString(outcome.PlanID)) {
		return false
	}
	switch outcome.State {
	case JobSucceeded:
		return outcome.Output != "" && outcome.ProblemCode == ""
	case JobCanceled:
		return outcome.Output == "" && outcome.ProblemCode == "" && outcome.RunID == 0
	case JobNeedsIntervention:
		return outcome.ProblemCode == "outcome_unknown" || outcome.ProblemCode == "recovery_required"
	case JobFailed:
		switch outcome.ProblemCode {
		case "forbidden", "not_found", "revision_conflict", "plan_stale", "approval_required", "approval_conflict", "workspace_locked",
			"invalid_intent", "unsupported_feature", "transport_unavailable", "internal_error", "apply_failed",
			"verification_failed", "job_timed_out":
			return true
		}
	}
	return false
}

func (w *Write) job(workspaceID, id string) (Job, error) {
	return scanJob(w.tx.QueryRowContext(w.ctx, "SELECT "+jobColumns+" FROM job WHERE workspace_id = ? AND id = ?", workspaceID, id))
}

func transitionJob(w *Write, job Job, outcome JobOutcome) (Job, error) {
	if job.RunID != 0 && outcome.RunID != 0 && job.RunID != outcome.RunID {
		return Job{}, ErrInvalidRecord
	}
	if outcome.RunID == 0 {
		outcome.RunID = job.RunID
	}
	now := time.Now().UTC()
	if now.Before(job.UpdatedAt) {
		now = job.UpdatedAt
	}
	at, err := timestamp(now)
	if err != nil {
		return Job{}, err
	}
	if _, err := w.tx.ExecContext(w.ctx, "UPDATE job SET state = ?, updated_at = ?, output = ?, problem_code = ?, run_id = ?, plan_id = ? WHERE id = ?",
		outcome.State, at, outcome.Output, outcome.ProblemCode, outcome.RunID, outcome.PlanID, job.ID); err != nil {
		return Job{}, err
	}
	if _, err := w.tx.ExecContext(w.ctx, `INSERT INTO job_event (job_id, sequence, time, state)
		SELECT ?, coalesce(max(sequence), 0) + 1, ?, ? FROM job_event WHERE job_id = ?`,
		job.ID, at, outcome.State, job.ID); err != nil {
		return Job{}, err
	}
	job.State = outcome.State
	job.UpdatedAt = now
	job.Output = outcome.Output
	job.ProblemCode = outcome.ProblemCode
	job.RunID = outcome.RunID
	return job, nil
}

func recoverInterruptedJobs(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM job
		WHERE state IN ('running', 'cancel_requested')
		OR (kind = 'apply' AND state = 'queued' AND NOT EXISTS (
			SELECT 1 FROM job_approval WHERE job_approval.job_id = job.id AND job_approval.workspace_id = job.workspace_id
		))`)
	if err != nil {
		return err
	}
	defer rows.Close()
	jobs := make([]Job, 0, MaxActiveJobs)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return err
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	w := Write{tx: tx, ctx: ctx}
	for _, job := range jobs {
		outcome := job.Kind.InterruptedOutcome()
		if job.State == JobQueued {
			outcome = JobOutcome{State: JobFailed, ProblemCode: "approval_required"}
		}
		if _, err := transitionJob(&w, job, outcome); err != nil {
			return err
		}
	}
	return nil
}

// InterruptedOutcome uses conservative classification when a worker has no
// authoritative result for an operation.
func (kind JobKind) InterruptedOutcome() JobOutcome {
	if kind == JobApply {
		return JobOutcome{State: JobNeedsIntervention, ProblemCode: "outcome_unknown"}
	}
	return JobOutcome{State: JobFailed, ProblemCode: "internal_error"}
}
