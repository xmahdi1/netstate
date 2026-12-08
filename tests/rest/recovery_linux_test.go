package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/state"
)

func testApprovedRecovery(t *testing.T, fixture approvalWorkspace, server http.Handler, tokens approvalTokens,
	source app.HistoryRun, beforeSnapshot int64, sourceApproval string, ip func(...string) []byte) {
	t.Helper()
	snapshot, err := fixture.service.Discover(t.Context(), app.DiscoverRequest{
		Manifest: fixture.revision.Manifest, StateDir: fixture.config.StateDir, KeyFile: fixture.config.KeyFile,
		Target: "edge", Enrollment: fixture.config.LabEnrollment,
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceID, err := source.PlanID.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/workspaces/%s/runs/%d/recovery-plans", workspaceID, source.ID)
	body := fmt.Sprintf(`{"planId":%q,"revision":"rev-1","snapshotIds":[%d]}`, sourceID, snapshot.ID)
	call(t, server, tokens.planner, path, "recovery-plan", body, http.StatusForbidden)
	stale := call(t, server, tokens.operator, path, "recovery-stale",
		fmt.Sprintf(`{"planId":%q,"revision":"rev-1","snapshotIds":[%d]}`, sourceID, beforeSnapshot),
		http.StatusAccepted).Header().Get("Location")
	failed := waitForJobState[app.PlanView](t, server, tokens.operator, stale, "failed")
	if failed.Problem == nil || failed.Problem.Code != "plan_stale" {
		t.Fatalf("recovery accepted a snapshot from before the source run: %+v", failed.Problem)
	}
	accepted := call(t, server, tokens.operator, path, "recovery-plan", body, http.StatusAccepted)
	location := accepted.Header().Get("Location")
	replay := call(t, server, tokens.operator, path, "recovery-plan", body, http.StatusAccepted)
	if location == "" || replay.Header().Get("Location") != location {
		t.Fatal("recovery plan replay did not return the same job")
	}
	recovery := waitForPlan(t, server, tokens.operator, location)
	if recovery.Plan.PreviewOnly || recovery.Plan.Recovery == nil ||
		recovery.Plan.Recovery.Run != source.ID || recovery.Plan.Recovery.Plan != source.PlanID {
		t.Fatalf("recovery was not bound to the exact source: %+v", recovery.Plan.Recovery)
	}
	local, err := fixture.service.PlanLabRecovery(t.Context(), app.LabRecoveryRequest{
		LabPlanRequest: app.LabPlanRequest{
			PlanningRequest: app.PlanningRequest{Manifest: fixture.revision.Manifest, StateDir: fixture.config.StateDir,
				KeyFile: fixture.config.KeyFile, SnapshotIDs: []int64{snapshot.ID}},
			Enrollment: fixture.config.LabEnrollment,
		},
		SourceRun: source.ID, SourceArtifact: filepath.Join(fixture.directory, "cli-plan.json"),
	}, filepath.Join(fixture.directory, "cli-recovery.json"), recovery.Plan.CreatedAt)
	if err != nil || local.ID != recovery.ID {
		t.Fatalf("CLI and REST recovery plan IDs differ: %x %x, %v", local.ID, recovery.ID, err)
	}
	id, approvals := approvalPath(t, recovery)
	apply := plans + "/" + id + "/applies"
	call(t, server, tokens.operator, apply, "apply-old-approval",
		fmt.Sprintf(`{"planId":%q,"approvalId":%q}`, id, sourceApproval), http.StatusConflict)
	result := call(t, server, tokens.approver, approvals, "approve-recovery",
		fmt.Sprintf(`{"planId":%q,"allowHighRisk":true}`, id), http.StatusCreated)
	var approval struct{ ID string }
	if err := json.Unmarshal(result.Body.Bytes(), &approval); err != nil || approval.ID == "" || approval.ID == sourceApproval {
		t.Fatalf("recovery approval = %s, %v", result.Body, err)
	}
	expectMTU(t, ip, 1450)
	dispatched := call(t, server, tokens.operator, apply, "apply-recovery",
		fmt.Sprintf(`{"planId":%q,"approvalId":%q}`, id, approval.ID), http.StatusAccepted)
	job := waitForJob[app.LabApplyView](t, server, tokens.operator, dispatched.Header().Get("Location"))
	run := job.Result.Output.Run
	if job.RunID == 0 || run.ID != job.RunID || run.RecoveryOf != source.ID ||
		run.PlanID != recovery.ID || run.Recovery != state.RecoveryRecovered {
		t.Fatalf("recovery job did not verify compensation: %+v", run)
	}
	expectMTU(t, ip, 1400)
	original, err := fixture.service.History(t.Context(), app.HistoryRequest{
		StateDir: fixture.config.StateDir, Workspace: fixture.revision.Name, Run: source.ID,
	})
	if err != nil || len(original.Runs) != 1 || !reflect.DeepEqual(original.Runs[0], source) {
		t.Fatalf("recovery changed the source journal: %+v, %v", original, err)
	}
}
