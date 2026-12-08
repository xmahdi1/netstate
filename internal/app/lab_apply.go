package app

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

const LabPlanMaxAge = 15 * time.Minute

var ErrLabApplyScope = errors.New("lab apply requires one enrolled Linux interface MTU in scoped ownership and one snapshot")

type LabPlanRequest struct {
	PlanningRequest
	Enrollment     string
	RecoverySource *PlanView
}

type LabApplyRequest struct {
	LabPlanRequest
	Artifact       string
	SourceArtifact string
	Confirmed      planner.PlanDigest
	AllowWrite     bool
}

// LabExecutionApproval carries the server's durable decision and authorization
// checks into the shared lab executor.
type LabExecutionApproval struct {
	ExpiresAt     time.Time
	AllowHighRisk bool
	Authorize     func(context.Context, preflight.Authorization) error
	RecordRun     func(context.Context, state.RunID) error
}

type LabRecoveryRequest struct {
	LabPlanRequest
	SourceRun      state.RunID
	SourceArtifact string
}

type LabReconcileRequest struct {
	LabVerifyRequest
	ConfirmedSettled bool
}

type LabApplyView struct {
	APIVersion string          `json:"apiVersion"`
	Workspace  intent.Name     `json:"workspace"`
	Run        HistoryRun      `json:"run"`
	Observed   json.RawMessage `json:"observed,omitempty"`
	SnapshotID int64           `json:"snapshotId,omitempty"`
}

type LabVerifyRequest struct {
	LabPlanRequest
	Artifact string
	Run      state.RunID
}

type LabVerificationView struct {
	APIVersion string                   `json:"apiVersion"`
	Run        state.RunID              `json:"run"`
	Field      planner.Field            `json:"field"`
	Expected   json.RawMessage          `json:"expected"`
	Observed   json.RawMessage          `json:"observed,omitempty"`
	Status     state.VerificationStatus `json:"status"`
	SnapshotID int64                    `json:"snapshotId,omitempty"`
	Reason     string                   `json:"reason,omitempty"`
}
