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

func (s Service) ApplyLab(context.Context, LabApplyRequest, time.Time) (LabApplyView, error) {
	return LabApplyView{}, state.ErrUnsupportedPlatform
}

func (s Service) VerifyLab(context.Context, LabVerifyRequest) (LabVerificationView, error) {
	return LabVerificationView{}, state.ErrUnsupportedPlatform
}
