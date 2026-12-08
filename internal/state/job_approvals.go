package state

import (
	"bytes"
	"context"
	"errors"
	"time"
)

var (
	ErrJobApprovalRequired = errors.New("an approved plan is required")
	ErrJobApprovalConflict = errors.New("approval does not match an available exact plan")
)

// JobApproval records a decision from the application's approval gate.
// The job store never treats client-supplied data as a decision by itself.
type JobApproval struct {
	ID            string
	WorkspaceID   string
	PlanID        string
	PolicyDigest  string
	Actor         string
	AllowHighRisk bool
	IssuedAt      time.Time
	ExpiresAt     time.Time
	JobID         string
}

type ApprovalSubmission struct {
	Approval       JobApproval
	IdempotencyKey string
	Digest         Digest
}

// ApplyApproval identifies the approval and expected policy for apply admission.
type ApplyApproval struct {
	ID           string
	PolicyDigest string
}

const approvalColumns = "id, workspace_id, plan_id, policy_digest, actor, allow_high_risk, issued_at, expires_at, coalesce(job_id, '')"

func (s *JobStore) RecordApproval(ctx context.Context, request ApprovalSubmission) (JobApproval, error) {
	record := request.Approval
	issued, issuedErr := timestamp(record.IssuedAt)
	expires, expiresErr := timestamp(record.ExpiresAt)
	if issuedErr != nil || expiresErr != nil || !record.ExpiresAt.After(record.IssuedAt) ||
		!validJobUUID(record.ID) || !validJobUUID(record.WorkspaceID) || record.JobID != "" ||
		!planIDPattern.MatchString(record.PlanID) || !planIDPattern.MatchString(record.PolicyDigest) ||
		!jobRef.MatchString(record.Actor) || !jobKey.MatchString(request.IdempotencyKey) || request.Digest == (Digest{}) {
		return JobApproval{}, ErrInvalidRecord
	}
	var result JobApproval
	err := s.store.Update(ctx, func(w *Write) error {
		existing, err := replayApproval(ctx, w.tx, request)
		switch {
		case err == nil:
			result = existing
			return nil
		case !errors.Is(err, ErrNotFound):
			return err
		}
		if _, err := w.tx.ExecContext(ctx, `INSERT INTO job_approval (
			id, workspace_id, plan_id, policy_digest, actor, allow_high_risk, issued_at, expires_at, idempotency_key, request_digest
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, record.ID, record.WorkspaceID, record.PlanID,
			record.PolicyDigest, record.Actor, record.AllowHighRisk, issued, expires, request.IdempotencyKey, request.Digest[:]); err != nil {
			return err
		}
		record.IssuedAt, record.ExpiresAt = record.IssuedAt.UTC(), record.ExpiresAt.UTC()
		result = record
		return nil
	})
	if err != nil {
		return JobApproval{}, err
	}
	return result, nil
}

// ReplayApproval inspects a prior submission without issuing another approval.
func (s *JobStore) ReplayApproval(ctx context.Context, request ApprovalSubmission) (JobApproval, error) {
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	return replayApproval(ctx, s.store.db, request)
}

func replayApproval(ctx context.Context, db jobQueryer, request ApprovalSubmission) (JobApproval, error) {
	var digest []byte
	record := request.Approval
	row := db.QueryRowContext(ctx, `SELECT `+approvalColumns+`, request_digest FROM job_approval
		WHERE workspace_id = ? AND actor = ? AND plan_id = ? AND idempotency_key = ?`,
		record.WorkspaceID, record.Actor, record.PlanID, request.IdempotencyKey)
	approval, err := scanApproval(row, &digest)
	if err != nil {
		return JobApproval{}, err
	}
	if !bytes.Equal(digest, request.Digest[:]) {
		return JobApproval{}, ErrIdempotencyConflict
	}
	return approval, nil
}

func (s *JobStore) Approval(ctx context.Context, workspaceID, id string) (JobApproval, error) {
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	return scanApproval(s.store.db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM job_approval WHERE workspace_id = ? AND id = ?", workspaceID, id))
}

func (w *Write) approval(workspaceID, id string) (JobApproval, error) {
	return scanApproval(w.tx.QueryRowContext(w.ctx, "SELECT "+approvalColumns+" FROM job_approval WHERE workspace_id = ? AND id = ?", workspaceID, id))
}

func (w *Write) bindApproval(request JobSubmission, claim ApplyApproval) error {
	record, err := w.approval(request.WorkspaceID, claim.ID)
	if err != nil {
		return err
	}
	now := time.Now()
	if record.PlanID != request.Target || record.PolicyDigest != claim.PolicyDigest || record.JobID != "" ||
		now.Before(record.IssuedAt) || !now.Before(record.ExpiresAt) {
		return ErrJobApprovalConflict
	}
	if _, err := w.tx.ExecContext(w.ctx, "UPDATE job_approval SET job_id = ? WHERE id = ?", request.ID, record.ID); err != nil {
		if errors.Is(classify(err), ErrConflict) {
			return ErrJobApprovalConflict
		}
		return err
	}
	return nil
}

func scanApproval(row interface{ Scan(...any) error }, extra ...any) (JobApproval, error) {
	var approval JobApproval
	var issued, expires string
	args := []any{&approval.ID, &approval.WorkspaceID, &approval.PlanID, &approval.PolicyDigest, &approval.Actor,
		&approval.AllowHighRisk, &issued, &expires, &approval.JobID}
	if err := row.Scan(append(args, extra...)...); err != nil {
		return JobApproval{}, classify(err)
	}
	approval.IssuedAt, _ = time.Parse(time.RFC3339Nano, issued)
	approval.ExpiresAt, _ = time.Parse(time.RFC3339Nano, expires)
	if approval.IssuedAt.IsZero() || !approval.ExpiresAt.After(approval.IssuedAt) {
		return JobApproval{}, ErrCorrupt
	}
	return approval, nil
}
