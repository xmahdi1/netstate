package rest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/execution"
	"github.com/xmahdi1/netstate/internal/preflight"
	"github.com/xmahdi1/netstate/internal/state"
)

func testApprovedApply(t *testing.T, fixture approvalWorkspace, server http.Handler, tokens approvalTokens,
	view app.PlanView, approvalID string, ip func(...string) []byte) app.HistoryRun {
	t.Helper()
	planID, _ := approvalPath(t, view)
	path := plans + "/" + planID + "/applies"
	body := fmt.Sprintf(`{"planId":%q,"approvalId":%q}`, planID, approvalID)
	call(t, server, tokens.approver, path, "apply-1", body, http.StatusForbidden)
	call(t, server, tokens.operator, path, "apply-missing",
		fmt.Sprintf(`{"planId":%q,"approvalId":"7c7bf529-360f-4d3e-83c9-000000000001"}`, planID), http.StatusNotFound)

	prepared, err := fixture.service.PrepareWorkspace(t.Context(), fixture.revision.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	linkFailure := errors.New("fixture could not record the run")
	_, err = prepared.ApplyApprovedLabPlan(t.Context(), app.LabPlanRequest{
		PlanningRequest: app.PlanningRequest{StateDir: fixture.config.StateDir, KeyFile: fixture.config.KeyFile},
		Enrollment:      fixture.config.LabEnrollment,
	}, view, app.LabExecutionApproval{
		ExpiresAt: view.Plan.ExpiresAt, AllowHighRisk: true,
		Authorize: func(context.Context, preflight.Authorization) error { return nil },
		RecordRun: func(context.Context, state.RunID) error { return linkFailure },
	}, time.Now())
	if !errors.Is(err, execution.ErrJournal) || !errors.Is(err, linkFailure) {
		t.Fatalf("run binding failure = %v", err)
	}
	expectMTU(t, ip, 1400)

	accepted := call(t, server, tokens.operator, path, "apply-1", body, http.StatusAccepted)
	location := accepted.Header().Get("Location")
	replay := call(t, server, tokens.operator, path, "apply-1", body, http.StatusAccepted)
	if location == "" || replay.Header().Get("Location") != location {
		t.Fatal("apply replay did not return the same job")
	}
	call(t, server, tokens.operator, path, "apply-1", body+" ", http.StatusConflict)
	call(t, server, tokens.operator, path, "apply-2", body, http.StatusConflict)
	finished := waitForJob[app.LabApplyView](t, server, tokens.operator, location)
	run := finished.Result.Output.Run
	if run.ID == 0 || run.ID != finished.RunID || run.PlanID != view.ID ||
		len(run.Operations) != 1 || run.Operations[0].Status != state.OperationApplied {
		t.Fatalf("apply job did not retain the exact journal: %+v", finished)
	}
	expectMTU(t, ip, 1450)
	return run
}

func testStaleApply(t *testing.T, server http.Handler, tokens approvalTokens, snapshot int64, ip func(...string) []byte) {
	t.Helper()
	secondLocation := call(t, server, tokens.planner, plans, "second-plan",
		fmt.Sprintf(`{"revision":"rev-1","snapshotIds":[%d],"mode":"for-apply"}`, snapshot),
		http.StatusAccepted).Header().Get("Location")
	secondPlan := waitForPlan(t, server, tokens.planner, secondLocation)
	secondID, secondPath := approvalPath(t, secondPlan)
	var secondApproval struct{ ID string }
	approved := call(t, server, tokens.approver, secondPath, "approve-second",
		fmt.Sprintf(`{"planId":%q,"allowHighRisk":true}`, secondID), http.StatusCreated)
	if err := json.Unmarshal(approved.Body.Bytes(), &secondApproval); err != nil || secondApproval.ID == "" {
		t.Fatalf("second approval = %s, %v", approved.Body, err)
	}
	stale := call(t, server, tokens.operator, plans+"/"+secondID+"/applies", "apply-stale",
		fmt.Sprintf(`{"planId":%q,"approvalId":%q}`, secondID, secondApproval.ID),
		http.StatusAccepted).Header().Get("Location")
	failed := waitForJobState[app.LabApplyView](t, server, tokens.operator, stale, "failed")
	if failed.Problem == nil || failed.Problem.Code != "plan_stale" {
		t.Fatalf("stale live state was not rejected by preflight: %+v", failed.Problem)
	}
	expectMTU(t, ip, 1450)
}

func expectMTU(t *testing.T, ip func(...string) []byte, want int) {
	t.Helper()
	var links []struct{ MTU int }
	if err := json.Unmarshal(ip("-json", "link", "show", "dev", "transit"), &links); err != nil ||
		len(links) != 1 || links[0].MTU != want {
		t.Fatalf("interface MTU = %+v, want %d, error %v", links, want, err)
	}
}
