package rest_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/api"
	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

const (
	workspaceID = "6610337f-9f8c-46ea-beb0-f3da95a78632"
	plans       = "/api/v1/workspaces/" + workspaceID + "/plans"
)

func TestPlanApprovalRejectsPreviewAndUnauthorizedRequests(t *testing.T) {
	fixture := newApprovalWorkspace(t)
	queue, err := state.Open(t.Context(), fixture.config.StateDir, "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queue.Close() })
	capabilities := (linuxfrr.Driver{}).Capabilities().Entries
	index := slices.IndexFunc(capabilities, func(entry driver.Capability) bool {
		return entry.Feature == driver.FeatureInterface && entry.Operation == driver.OperationDiscover
	})
	if index < 0 {
		t.Fatal("fixture requires interface discovery")
	}
	id, err := queue.SaveDiscoveredObservation(t.Context(), driver.Observation{
		Device:      intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}},
		Capability:  capabilities[index].CapabilityRequest,
		ObservedAt:  time.Now(),
		Fingerprint: "synthetic-interface",
		Complete:    true,
		Fields: []driver.ObservedField{{
			Resource: intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "transit"}},
			Field:    "mtu", State: intent.ObservationPresent, Value: []byte("1400"),
		}},
	}, state.FileSnapshotKeys(fixture.config.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.adopt(t, id)
	server, tokens := fixture.start(t)
	body := fmt.Sprintf(`{"revision":"rev-1","snapshotIds":[%d]}`, id)
	location := call(t, server, tokens.planner, plans, "preview", body, http.StatusAccepted).Header().Get("Location")
	view := waitForPlan(t, server, tokens.planner, location)
	if !view.Plan.PreviewOnly {
		t.Fatal("expected a read-only preview")
	}
	planID, path := approvalPath(t, view)
	body = fmt.Sprintf(`{"planId":%q}`, planID)
	call(t, server, "", path, "approval", body, http.StatusUnauthorized)
	call(t, server, tokens.planner, path, "approval", body, http.StatusForbidden)
	call(t, server, tokens.approver, path, "approval", `{"planId":"different"}`, http.StatusBadRequest)
	call(t, server, tokens.approver, path, "approval",
		fmt.Sprintf(`{"planId":%q,"allowHighRisk":null}`, planID), http.StatusBadRequest)
	call(t, server, tokens.approver, path, "approval", body, http.StatusUnprocessableEntity)
	call(t, server, tokens.operator, plans+"/"+planID+"/applies", "apply-preview",
		fmt.Sprintf(`{"planId":%q,"approvalId":"7c7bf529-360f-4d3e-83c9-000000000001"}`, planID), http.StatusUnprocessableEntity)
}

func TestIsolatedLinuxApprovalAndApply(t *testing.T) {
	if os.Getenv("NETSTATE_TEST_REST_LAB") != "1" {
		t.Skip("set NETSTATE_TEST_REST_LAB=1 to run the isolated Linux API lab")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for _, scenario := range []string{"apply", "recovery"} {
		t.Run(scenario, func(t *testing.T) {
			child := exec.CommandContext(ctx, "unshare", "--net", executable, "-test.run=^TestIsolatedLinuxApprovalAndApplyChild$", "-test.v")
			child.Env = append(os.Environ(), "NETSTATE_TEST_REST_LAB_CHILD="+scenario)
			output, err := child.CombinedOutput()
			if err != nil {
				t.Fatalf("isolated API lab: %v\n%s", err, output)
			}
			t.Logf("%s", output)
		})
	}
}

func TestIsolatedLinuxApprovalAndApplyChild(t *testing.T) {
	scenario := os.Getenv("NETSTATE_TEST_REST_LAB_CHILD")
	if scenario != "apply" && scenario != "recovery" {
		t.Skip("run by the isolated Linux API lab")
	}
	current, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(current, initial) {
		t.Fatalf("test requires a separate network namespace: %v", err)
	}
	ip := func(args ...string) []byte {
		t.Helper()
		data, err := exec.CommandContext(t.Context(), "/usr/sbin/ip", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("ip %v: %v\n%s", args, err, data)
		}
		return data
	}
	ip("link", "add", "transit", "type", "veth", "peer", "name", "test-peer")
	ip("link", "set", "transit", "mtu", "1400", "up")
	fingerprint, err := linuxfrr.NamespaceFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	fixture := newApprovalWorkspace(t)
	fixture.config.LabEnrollment = writeFixture(t, fixture.directory, "enrollment.json", fmt.Sprintf(`{
		"apiVersion":"netstate.io/lab-enrollment/v1alpha1","workspace":"lab","target":{"name":"edge"},
		"fingerprint":%q,"feature":"interface","resources":[{"name":"transit","fields":["mtu"]}]
	}`, fingerprint))
	snapshot, err := fixture.service.Discover(t.Context(), app.DiscoverRequest{
		Manifest: fixture.revision.Manifest, StateDir: fixture.config.StateDir, KeyFile: fixture.config.KeyFile,
		Target: "edge", Enrollment: fixture.config.LabEnrollment,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.adopt(t, snapshot.ID)
	server, tokens := fixture.start(t)
	body := fmt.Sprintf(`{"revision":"rev-1","snapshotIds":[%d],"mode":"for-apply"}`, snapshot.ID)
	location := call(t, server, tokens.planner, plans, "plan", body, http.StatusAccepted).Header().Get("Location")
	view := waitForPlan(t, server, tokens.planner, location)
	if view.Plan.PreviewOnly || len(view.Plan.Changes) != 1 {
		t.Fatalf("expected a qualified MTU plan: %+v", view.Plan)
	}
	local, err := fixture.service.PlanLab(t.Context(), app.LabPlanRequest{
		PlanningRequest: app.PlanningRequest{Manifest: fixture.revision.Manifest, StateDir: fixture.config.StateDir,
			KeyFile: fixture.config.KeyFile, SnapshotIDs: []int64{snapshot.ID}, MaxAge: app.LabPlanMaxAge},
		Enrollment: fixture.config.LabEnrollment,
	}, filepath.Join(fixture.directory, "cli-plan.json"), view.Plan.CreatedAt)
	if err != nil || local.ID != view.ID {
		t.Fatalf("CLI and REST plan IDs differ: %x %x, %v", local.ID, view.ID, err)
	}
	planID, path := approvalPath(t, view)
	call(t, server, tokens.approver, path, "approve-risk", fmt.Sprintf(`{"planId":%q}`, planID), http.StatusConflict)
	body = fmt.Sprintf(`{"planId":%q,"allowHighRisk":true}`, planID)
	first := call(t, server, tokens.approver, path, "approve-1", body, http.StatusCreated)
	replay := call(t, server, tokens.approver, path, "approve-1", body, http.StatusCreated)
	if first.Body.String() != replay.Body.String() {
		t.Fatalf("approval replay = %s, want %s", replay.Body, first.Body)
	}
	call(t, server, tokens.approver, path, "approve-1", body+" ", http.StatusConflict)
	var approval struct {
		ID, PlanID, Actor, PolicyDigest string
		ExpiresAt                       time.Time
		AllowHighRisk                   bool
	}
	if err := json.Unmarshal(first.Body.Bytes(), &approval); err != nil || approval.ID == "" ||
		approval.PlanID != planID || approval.Actor != "approver" || !approval.ExpiresAt.Equal(view.Plan.ExpiresAt) || !approval.AllowHighRisk {
		t.Fatalf("approval = %+v, %v", approval, err)
	}
	policy, _ := view.Plan.Binding.PolicyDigest.MarshalText()
	if approval.PolicyDigest != string(policy) {
		t.Fatal("approval did not bind the reviewed policy")
	}
	age := int(time.Since(snapshot.CapturedAt).Seconds()) + 3
	expiringLocation := call(t, server, tokens.planner, plans, "expiring-plan",
		fmt.Sprintf(`{"revision":"rev-1","snapshotIds":[%d],"mode":"for-apply","maxAgeSeconds":%d}`, snapshot.ID, age),
		http.StatusAccepted).Header().Get("Location")
	expiring := waitForPlan(t, server, tokens.planner, expiringLocation)
	time.Sleep(time.Until(expiring.Plan.ExpiresAt))
	expiredID, expiredPath := approvalPath(t, expiring)
	call(t, server, tokens.approver, expiredPath, "approve-expired",
		fmt.Sprintf(`{"planId":%q,"allowHighRisk":true}`, expiredID), http.StatusConflict)

	var links []struct{ MTU int }
	if err := json.Unmarshal(ip("-json", "link", "show", "dev", "transit"), &links); err != nil ||
		len(links) != 1 || links[0].MTU != 1400 {
		t.Fatalf("approval changed the interface: %+v, %v", links, err)
	}
	run := testApprovedApply(t, fixture, server, tokens, view, approval.ID, ip)
	if scenario == "recovery" {
		testApprovedRecovery(t, fixture, server, tokens, run, snapshot.ID, approval.ID, ip)
		return
	}
	testStaleApply(t, server, tokens, view.Plan.Binding.Targets[0].Snapshots[0].ID, ip)
}

type approvalWorkspace struct {
	directory string
	revision  api.WorkspaceRevision
	config    api.PlanWorkspace
	service   app.Service
}

const approvalIntent = `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: lab}
spec:
  sources: [network.yaml]
  management:
    adopt:
      - device: {name: edge}
        resource: {kind: Interface, name: transit}
        fields: [mtu]
`

func newApprovalWorkspace(t *testing.T) approvalWorkspace {
	t.Helper()
	dir := t.TempDir()
	path := writeFixture(t, dir, "netstate.yaml", approvalIntent)
	writeFixture(t, dir, "network.yaml", `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge}
spec:
  driver: linux.frr
  interfaces: {transit: transit}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: transit}
spec:
  targets:
    - device: {name: edge}
      interface: transit
      mtu: 1450
`)
	now := time.Now().UTC()
	return approvalWorkspace{
		directory: dir, service: app.New("test"),
		revision: api.WorkspaceRevision{ID: workspaceID, Name: "lab", Revision: "rev-1", Manifest: path, CreatedAt: now, UpdatedAt: now},
		config: api.PlanWorkspace{WorkspaceID: workspaceID, StateDir: filepath.Join(dir, "state"),
			KeyFile: writeFixture(t, dir, "snapshot.key", strings.Repeat("k", 32))},
	}
}

func (fixture approvalWorkspace) adopt(t *testing.T, id int64) {
	t.Helper()
	request := app.AdoptRequest{Manifest: fixture.revision.Manifest, StateDir: fixture.config.StateDir,
		KeyFile: fixture.config.KeyFile, SnapshotID: id}
	view, err := fixture.service.Adopt(t.Context(), request, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request.Approval = view.ID
	if view, err = fixture.service.Adopt(t.Context(), request, time.Now()); err != nil || !view.Adopted {
		t.Fatalf("adoption = %+v, %v", view, err)
	}
	writeFixture(t, fixture.directory, "netstate.yaml", strings.Replace(approvalIntent, "    adopt:", "    ownership:", 1))
}

type approvalTokens struct{ planner, approver, operator string }

func (fixture approvalWorkspace) start(t *testing.T) (*api.Server, approvalTokens) {
	t.Helper()
	plannerToken, plannerIdentity := testIdentity("planner", api.Planner)
	approverToken, approverIdentity := testIdentity("approver", api.Approver)
	operatorToken, operatorIdentity := testIdentity("operator", api.Operator)
	auth, err := api.NewAuthorizer([]api.IdentityConfig{plannerIdentity, approverIdentity, operatorIdentity})
	if err != nil {
		t.Fatal(err)
	}
	server, err := api.NewServer(api.ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.RegisterReadRoutes(t.Context(), fixture.service, []api.WorkspaceRevision{fixture.revision}); err != nil {
		t.Fatal(err)
	}
	queue, err := state.OpenJobStore(t.Context(), filepath.Join(fixture.directory, "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queue.Close() })
	workers, err := server.RegisterJobRoutes(queue)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.RegisterPlanRoutes([]api.PlanWorkspace{fixture.config}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- workers.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return server, approvalTokens{planner: plannerToken, approver: approverToken, operator: operatorToken}
}

func testIdentity(actor string, role api.Role) (string, api.IdentityConfig) {
	raw := sha256.Sum256([]byte("fixture token " + actor))
	digest := sha256.Sum256(raw[:])
	return base64.RawURLEncoding.EncodeToString(raw[:]), api.IdentityConfig{
		ID: actor, TokenDigests: []string{hex.EncodeToString(digest[:])},
		Workspaces: map[string][]api.Role{workspaceID: {role}},
	}
}

func writeFixture(t *testing.T, directory, name, contents string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func approvalPath(t *testing.T, view app.PlanView) (string, string) {
	t.Helper()
	encoded, err := view.ID.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	id := string(encoded)
	return id, plans + "/" + id + "/approvals"
}

func call(t *testing.T, handler http.Handler, token, path, key, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s returned %d, want %d. Response %s", method, path, w.Code, status, w.Body)
	}
	return w
}

func waitForPlan(t *testing.T, handler http.Handler, token, path string) app.PlanView {
	t.Helper()
	return waitForJob[app.PlanView](t, handler, token, path).Result.Output
}

type jobResponse[T any] struct {
	State   string
	RunID   state.RunID
	Result  struct{ Output T }
	Problem *struct{ Code string }
}

func waitForJob[T any](t *testing.T, handler http.Handler, token, path string) jobResponse[T] {
	t.Helper()
	return waitForJobState[T](t, handler, token, path, "succeeded")
}

func waitForJobState[T any](t *testing.T, handler http.Handler, token, path, expected string) jobResponse[T] {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		response := call(t, handler, token, path, "", "", http.StatusOK)
		var job jobResponse[T]
		if err := json.Unmarshal(response.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		switch job.State {
		case expected:
			return job
		case "queued", "running":
			if time.Now().Before(deadline) {
				time.Sleep(250 * time.Millisecond)
				continue
			}
		}
		t.Fatalf("job did not reach %s: %s", expected, response.Body)
	}
}
