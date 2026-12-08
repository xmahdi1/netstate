package state

import (
	"context"
	"math"
	"time"
)

// AuditEvent contains only the metadata needed to reconstruct an operation.
type AuditEvent struct {
	Sequence      int64
	Time          time.Time
	Actor         string
	Action        string
	Outcome       string
	CorrelationID string
	PlanID        string
	JobID         string
	RunID         RunID
	ApprovalID    string
}

// AuditEvents reads the newest events in a workspace, before the given
// sequence. Passing zero starts at the most recent event.
func (s *JobStore) AuditEvents(ctx context.Context, workspaceID string, before int64, limit int) ([]AuditEvent, error) {
	if !validJobUUID(workspaceID) || before < 0 || limit < 1 || limit > 101 {
		return nil, ErrInvalidRecord
	}
	if before == 0 {
		before = math.MaxInt64
	}
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	rows, err := s.store.db.QueryContext(ctx, `SELECT sequence, time, actor, action, outcome, correlation_id, plan_id, job_id, run_id, approval_id
		FROM audit_event WHERE workspace_id = ? AND sequence < ? ORDER BY sequence DESC LIMIT ?`, workspaceID, before, limit)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	events := make([]AuditEvent, 0, limit)
	for rows.Next() {
		var event AuditEvent
		var timestamp string
		if err := rows.Scan(&event.Sequence, &timestamp, &event.Actor, &event.Action, &event.Outcome, &event.CorrelationID,
			&event.PlanID, &event.JobID, &event.RunID, &event.ApprovalID); err != nil {
			return nil, classify(err)
		}
		event.Time, err = time.Parse(time.RFC3339Nano, timestamp)
		if err != nil {
			return nil, ErrCorrupt
		}
		events = append(events, event)
	}
	return events, classify(rows.Err())
}
