package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

const plansPath = "/api/v1/workspaces/" + redWorkspace + "/plans"

func TestRESTPlanPreviewMatchesLocalReview(t *testing.T) {
	server, workers, revision, token, other := compileJobFixture(t)
	viewer, digest := testToken("plan viewer")
	viewerAuth, err := NewAuthorizer([]IdentityConfig{{
		ID: "plan-viewer", TokenDigests: []string{digest}, Workspaces: map[string][]Role{redWorkspace: {Viewer}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server.authorizer.credentials = append(server.authorizer.credentials, viewerAuth.credentials...)
	request := preparePlanFixture(t, server, revision, time.Now().Add(-2*time.Second))
	db := filepath.Join(request.StateDir, "state.db")
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}

	body := fmt.Sprintf(`{"revision":"rev-1","snapshotIds":[%d]}`, request.SnapshotIDs[0])
	jobRequest(t, server, other, plansPath, "plan-1", body, http.StatusNotFound)
	jobRequest(t, server, viewer, plansPath, "plan-1", body, http.StatusForbidden)
	jobRequest(t, server, token, plansPath, "plan-bad", `{"revision":"rev-1","snapshotIds":[1,1]}`, http.StatusBadRequest)
	jobRequest(t, server, token, plansPath, "plan-bad", body[:len(body)-1]+`,"maxAgeSeconds":null}`, http.StatusBadRequest)
	jobRequest(t, server, token, plansPath, "plan-missing", `{"revision":"rev-1","snapshotIds":[99999]}`, http.StatusNotFound)
	jobRequest(t, server, token, plansPath, "plan-stale-revision", strings.Replace(body, "rev-1", "rev-0", 1), http.StatusConflict)
	jobRequest(t, server, token, plansPath, "plan-write",
		body[:len(body)-1]+`,"mode":"for-apply"}`, http.StatusUnprocessableEntity)

	location := jobRequest(t, server, token, plansPath, "plan-1", body, http.StatusAccepted).Header().Get("Location")
	replay := jobRequest(t, server, token, plansPath, "plan-1", body, http.StatusAccepted)
	if replay.Header().Get("Location") != location {
		t.Fatal("plan replay returned a different job")
	}
	stale := jobRequest(t, server, token, plansPath, "plan-stale-snapshot",
		body[:len(body)-1]+`,"maxAgeSeconds":1}`, http.StatusAccepted).Header().Get("Location")
	startJobWorkers(t, workers)
	result := awaitJob(t, server, token, location, state.JobSucceeded)
	var remote app.PlanView
	if result.Result == nil || result.Result.Kind != state.JobPlan || json.Unmarshal(result.Result.Output, &remote) != nil ||
		!remote.Plan.PreviewOnly || remote.Expired || remote.SavedPath != "" || len(remote.Plan.Binding.Targets) != 1 {
		t.Fatalf("unexpected plan output %+v", result)
	}
	expiredSnapshot := awaitJob(t, server, token, stale, state.JobFailed)
	if expiredSnapshot.Result != nil || expiredSnapshot.Problem == nil || expiredSnapshot.Problem.Code != "plan_stale" {
		t.Fatalf("expired snapshot problem = %+v", expiredSnapshot.Problem)
	}
	local, err := app.New("test").PreviewPlan(t.Context(), request, "", remote.Plan.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(local)
	if err != nil || !bytes.Equal(want, result.Result.Output) {
		t.Fatalf("local and REST plan differ: %v", err)
	}
	id, err := remote.ID.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	read := jobRequest(t, server, viewer, plansPath+"/"+string(id), "", "", http.StatusOK)
	if !bytes.Equal(bytes.TrimSpace(read.Body.Bytes()), want) {
		t.Fatalf("saved plan differs from job result: %s", read.Body)
	}
	jobRequest(t, server, other, plansPath+"/"+string(id), "", "", http.StatusNotFound)
	jobRequest(t, server, viewer, plansPath+"/bad-id", "", "", http.StatusBadRequest)
	jobRequest(t, server, viewer, plansPath+"/"+strings.Repeat("a", 64), "", "", http.StatusNotFound)
	for _, private := range []string{db, request.KeyFile, "credentialRef", "managementAddress", "synthetic-fingerprint"} {
		if strings.Contains(read.Body.String(), private) {
			t.Fatalf("plan exposed %q", private)
		}
	}
	after, err := os.ReadFile(db)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("plan altered the workspace database: %v", err)
	}
}

func preparePlanFixture(t *testing.T, server *Server, revision WorkspaceRevision, observedAt time.Time) app.PlanningRequest {
	t.Helper()
	directory := filepath.Dir(revision.Manifest)
	stateDir := filepath.Join(directory, "state")
	store, err := state.Open(t.Context(), stateDir, revision.Name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	key := sha256.Sum256([]byte("preview plan fixture key"))
	keyFile := filepath.Join(directory, "snapshot.key")
	if err := os.WriteFile(keyFile, key[:], 0o600); err != nil {
		t.Fatal(err)
	}
	device := intent.ResourceID{Workspace: revision.Name, ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "linux-edge"}}
	resource := intent.ResourceID{Workspace: revision.Name, ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "transit"}}
	capabilities := (linuxfrr.Driver{}).Capabilities().Entries
	index := slices.IndexFunc(capabilities, func(entry driver.Capability) bool {
		return entry.Feature == driver.FeatureInterface && entry.Operation == driver.OperationDiscover
	})
	if index < 0 {
		t.Fatal("fixture requires the Linux interface discovery capability")
	}
	id, err := store.SaveDiscoveredObservation(t.Context(), driver.Observation{
		Device: device, Capability: capabilities[index].CapabilityRequest, ObservedAt: observedAt.UTC(),
		Fingerprint: "synthetic-fingerprint", Complete: true,
		Fields: []driver.ObservedField{{Resource: resource, Field: "adminState", State: intent.ObservationPresent, Value: []byte(`"up"`)}},
	}, state.FileSnapshotKeys(keyFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := server.RegisterPlanRoutes([]PlanWorkspace{{WorkspaceID: revision.ID, StateDir: stateDir, KeyFile: keyFile}}); err != nil {
		t.Fatal(err)
	}
	return app.PlanningRequest{Manifest: revision.Manifest, StateDir: stateDir, KeyFile: keyFile,
		SnapshotIDs: []int64{id}, MaxAge: maxSnapshotAge * time.Second}
}
