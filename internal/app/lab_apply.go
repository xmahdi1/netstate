package app

import (
	"errors"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
)

const LabPlanMaxAge = 15 * time.Minute

var ErrLabApplyScope = errors.New("lab apply requires one enrolled Linux interface MTU in scoped ownership and one snapshot")

type LabPlanRequest struct {
	PlanningRequest
	Enrollment string
}

type LabApplyRequest struct {
	LabPlanRequest
	Artifact   string
	Confirmed  planner.PlanDigest
	AllowWrite bool
}

type LabApplyView struct {
	APIVersion string      `json:"apiVersion"`
	Workspace  intent.Name `json:"workspace"`
	Run        HistoryRun  `json:"run"`
}
