package app

import (
	"context"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

const (
	DefaultHistoryLimit = 20
	MaxHistoryLimit     = 100
)

type HistoryRequest struct {
	StateDir  string
	Workspace intent.Name
	Run       state.RunID
	Before    state.RunID
	Limit     int
}

type HistoryView struct {
	APIVersion string       `json:"apiVersion"`
	Workspace  intent.Name  `json:"workspace"`
	Runs       []HistoryRun `json:"runs"`
	NextBefore state.RunID  `json:"nextBefore,omitempty"`
}

type HistoryRun struct {
	ID            state.RunID          `json:"id"`
	PlanID        planner.PlanDigest   `json:"planId"`
	State         string               `json:"state"`
	Prepared      bool                 `json:"prepared"`
	CreatedAt     time.Time            `json:"createdAt"`
	InterruptedAt time.Time            `json:"interruptedAt,omitzero"`
	FinishedAt    time.Time            `json:"finishedAt,omitzero"`
	RecoveryOf    state.RunID          `json:"recoveryOf,omitempty"`
	Recovery      state.RecoveryStatus `json:"recovery,omitempty"`
	Operations    []HistoryOperation   `json:"operations,omitempty"`
}

type HistoryOperation struct {
	Position         int                   `json:"position"`
	Device           intent.ResourceID     `json:"device"`
	Resource         intent.ResourceID     `json:"resource"`
	IntentDigest     planner.PlanDigest    `json:"intentDigest"`
	Status           state.OperationStatus `json:"status"`
	StartedAt        time.Time             `json:"startedAt,omitzero"`
	ResultAt         time.Time             `json:"resultAt,omitzero"`
	Reconciled       state.OperationStatus `json:"reconciled,omitempty"`
	ReconciledAt     time.Time             `json:"reconciledAt,omitzero"`
	Evidence         planner.PlanDigest    `json:"evidenceDigest,omitzero"`
	ReadbackSnapshot int64                 `json:"readbackSnapshot,omitempty"`
	Readback         state.OperationStatus `json:"readback,omitempty"`
}

// History inspects a workspace without migrating its database, changing journal
// state, or opening device sessions. It never loads an observation payload.
func (s Service) History(ctx context.Context, req HistoryRequest) (HistoryView, error) {
	if req.Run < 0 || req.Before < 0 || req.Limit < 0 || req.Limit > MaxHistoryLimit ||
		(req.Run != 0 && (req.Before != 0 || req.Limit != 0)) {
		return HistoryView{}, state.ErrInvalidRecord
	}
	store, err := state.OpenReadOnly(ctx, req.StateDir, req.Workspace)
	if err != nil {
		return HistoryView{}, err
	}
	defer store.Close()
	view := HistoryView{APIVersion: "netstate.io/history/v1alpha1", Workspace: req.Workspace, Runs: []HistoryRun{}}
	if req.Run != 0 {
		record, err := store.ExecutionJournal(ctx, req.Run)
		if err != nil {
			return HistoryView{}, err
		}
		view.Runs = append(view.Runs, journalHistoryRun(record))
		return view, nil
	}

	limit := req.Limit
	if limit == 0 {
		limit = DefaultHistoryLimit
	}
	records, err := store.ExecutionRecords(ctx, req.Before, limit+1)
	if err != nil {
		return HistoryView{}, err
	}
	if len(records) > limit {
		view.NextBefore = records[limit-1].ID
		records = records[:limit]
	}
	for _, record := range records {
		view.Runs = append(view.Runs, historyRun(record))
	}
	return view, nil
}

func journalHistoryRun(record state.ExecutionJournal) HistoryRun {
	run := historyRun(record.ExecutionRecord)
	for _, op := range record.Operations {
		run.Operations = append(run.Operations, HistoryOperation{
			Position: op.Position, Device: op.Device, Resource: op.Resource, IntentDigest: planner.PlanDigest(op.Digest),
			Status: op.Status, StartedAt: op.StartedAt, ResultAt: op.ResultAt, Reconciled: op.Reconciled,
			ReconciledAt: op.ReconciledAt, Evidence: planner.PlanDigest(op.Evidence),
			ReadbackSnapshot: op.ReadbackSnapshot, Readback: op.Readback,
		})
	}
	return run
}

func historyRun(record state.ExecutionRecord) HistoryRun {
	stage := "unfinished"
	if !record.FinishedAt.IsZero() {
		stage = "finished"
	} else if !record.InterruptedAt.IsZero() {
		stage = "interrupted"
	}
	return HistoryRun{ID: record.ID, PlanID: planner.PlanDigest(record.Plan), State: stage, Prepared: record.Prepared,
		CreatedAt: record.CreatedAt, InterruptedAt: record.InterruptedAt, FinishedAt: record.FinishedAt,
		RecoveryOf: record.RecoveryOf, Recovery: record.Recovery}
}
