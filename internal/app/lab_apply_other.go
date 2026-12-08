//go:build !linux

package app

import (
	"context"
	"time"

	"github.com/xmahdi1/netstate/internal/state"
)

func (s Service) PlanLab(context.Context, LabPlanRequest, string, time.Time) (PlanView, error) {
	return PlanView{}, state.ErrUnsupportedPlatform
}

func (p PreparedWorkspace) IssueLabPlan(context.Context, LabPlanRequest, time.Time) (PlanView, error) {
	return PlanView{}, state.ErrUnsupportedPlatform
}

func (p PreparedWorkspace) ApproveLabPlan(context.Context, LabPlanRequest, PlanView, bool, time.Time) error {
	return state.ErrUnsupportedPlatform
}

func (s Service) ApplyLab(context.Context, LabApplyRequest, time.Time) (LabApplyView, error) {
	return LabApplyView{}, state.ErrUnsupportedPlatform
}

func (p PreparedWorkspace) ApplyApprovedLabPlan(context.Context, LabPlanRequest, PlanView, LabExecutionApproval, time.Time) (LabApplyView, error) {
	return LabApplyView{}, state.ErrUnsupportedPlatform
}

func (s Service) VerifyLab(context.Context, LabVerifyRequest) (LabVerificationView, error) {
	return LabVerificationView{}, state.ErrUnsupportedPlatform
}

func (s Service) PlanLabRecovery(context.Context, LabRecoveryRequest, string, time.Time) (PlanView, error) {
	return PlanView{}, state.ErrUnsupportedPlatform
}

func (p PreparedWorkspace) IssueLabRecovery(context.Context, LabPlanRequest, state.RunID, time.Time) (PlanView, error) {
	return PlanView{}, state.ErrUnsupportedPlatform
}

func (s Service) ReconcileLab(context.Context, LabReconcileRequest) (LabApplyView, error) {
	return LabApplyView{}, state.ErrUnsupportedPlatform
}
