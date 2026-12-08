package server_test

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/api"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
	"github.com/xmahdi1/netstate/internal/transport"
)

func TestServerDenialsLogOnlyApprovedFields(t *testing.T) {
	const otherWorkspace = "629718df-a67f-40f7-937b-03d756ebc25f"
	const bodyMarker = "fixture-request-content"
	const headerMarker = "fixture-header-content"
	const queryMarker = "fixture-query-content"
	fixture := setup(t)
	viewer, token := auditIdentity("viewer", workspaceID, api.Viewer)
	auth, err := api.NewAuthorizer([]api.IdentityConfig{viewer})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	server, err := api.NewServer(api.ServerConfig{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}, auth)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	err = server.RegisterReadRoutes(t.Context(), fixture.service, []api.WorkspaceRevision{{
		ID: workspaceID, Name: "example-lab", Revision: "rev-1", Manifest: filepath.Join(fixture.directory, "netstate.yaml"),
		CreatedAt: at, UpdatedAt: at,
	}})
	if err != nil {
		t.Fatal(err)
	}
	queue, err := state.OpenJobStore(t.Context(), filepath.Join(fixture.directory, "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	defer queue.Close()
	if _, err := server.RegisterJobRoutes(queue); err != nil {
		t.Fatal(err)
	}
	if err := server.RegisterPlanRoutes(nil); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, workspace, token, actor, loggedWorkspace, code string
		status                                               int
	}{
		{"unverified token", workspaceID, fixture.token, "", "", "unauthenticated", http.StatusUnauthorized},
		{"viewer denied", workspaceID, token, "viewer", workspaceID, "forbidden", http.StatusForbidden},
		{"other workspace", otherWorkspace, token, "viewer", "", "not_found", http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs.Reset()
			plan := strings.Repeat("a", 64)
			path := "/api/v1/workspaces/" + test.workspace + "/plans/" + plan + "/applies"
			request := httptest.NewRequest(http.MethodPost, path+"?note="+queryMarker, strings.NewReader(bodyMarker))
			request.Header.Set("Authorization", "Bearer "+test.token)
			request.Header.Set("Idempotency-Key", headerMarker)
			request.Header.Set("X-Request-ID", headerMarker)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			var problem struct {
				Code          string `json:"code"`
				CorrelationID string `json:"correlationId"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil || response.Code != test.status ||
				problem.Code != test.code || problem.CorrelationID == "" {
				t.Fatalf("unexpected denial status %d, code %q, or missing correlation ID (%v)", response.Code, problem.Code, err)
			}
			var event struct {
				Action, Actor, Code, CorrelationID, Outcome, WorkspaceID string
				Status                                                   int
			}
			if err := json.Unmarshal(logs.Bytes(), &event); err != nil || event.Action != "plan:apply" || event.Actor != test.actor ||
				event.Code != test.code || event.CorrelationID != problem.CorrelationID || event.Outcome != "denied" ||
				event.WorkspaceID != test.loggedWorkspace || event.Status != test.status {
				t.Fatalf("denial log missing expected metadata (%v)", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(logs.Bytes(), &fields); err != nil {
				t.Fatal(err)
			}
			for key := range fields {
				if !slices.Contains([]string{"action", "actor", "code", "correlationId", "level", "msg", "outcome",
					"status", "time", "workspaceId"}, key) {
					t.Fatal("denial log included an extra field")
				}
			}
			for _, private := range []string{token, fixture.token, viewer.TokenDigests[0], bodyMarker, headerMarker,
				queryMarker, plan, otherWorkspace} {
				if bytes.Contains(logs.Bytes(), []byte(private)) || bytes.Contains(response.Body.Bytes(), []byte(private)) {
					t.Fatal("server included private request data")
				}
			}
		})
	}
	logs.Reset()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/"+workspaceID+"/compilations",
		strings.NewReader(`{"revision":"rev-1","extra":"`+bodyMarker+`"}`))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "fixture-compile")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_request") ||
		strings.Contains(response.Body.String(), bodyMarker) || logs.Len() != 0 {
		t.Fatal("unsupported request fields were accepted, logged, or echoed")
	}
	if _, err := queue.ClaimJob(t.Context()); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("rejected requests reached the job queue: %v", err)
	}
}

func TestServerRejectsLinkedStateDirectory(t *testing.T) {
	fixture := setup(t)
	const privateDir = "fixture-private-state"
	stateDir := filepath.Join(fixture.directory, privateDir)
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(stateDir, filepath.Join(fixture.directory, "linked-state")); err != nil {
		t.Fatal(err)
	}
	var key [32]byte
	rand.Read(key[:])
	writeFile(t, filepath.Join(fixture.directory, "state.key"), key[:])
	config := filepath.Join(fixture.directory, "server.yaml")
	writeFile(t, config, []byte(fixture.config+"    stateDir: linked-state\n    keyFile: state.key\n"))
	err := api.Serve(t.Context(), fixture.service, config, nil, func(string) error {
		t.Error("unsafe state directory reached the listener")
		return errors.New("stop")
	})
	if !errors.Is(err, state.ErrUnsafeLocation) || strings.Contains(err.Error(), privateDir) ||
		strings.Contains(err.Error(), fixture.directory) {
		t.Fatal("unsafe state directory was accepted or its path was exposed")
	}
	if _, err := os.Stat(filepath.Join(stateDir, ".writer.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsafe state directory was opened for writes")
	}
}

func TestDeviceEnrollmentRequiresAnAllowedAddress(t *testing.T) {
	address := netip.MustParseAddrPort("192.0.2.10:443")
	device := intent.ResourceID{Workspace: "example-lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}}
	workspace := api.WorkspaceTrust{
		WorkspaceID: workspaceID, WorkspaceName: device.Workspace,
		Allowed: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")},
		TLS: []transport.TLSEnrollment{{
			Endpoint:   transport.Endpoint{Device: device, Address: address},
			ServerName: "edge.example", Roots: x509.NewCertPool(),
		}},
	}
	if _, err := api.NewDeviceTrust([]api.WorkspaceTrust{workspace}, time.Second); !errors.Is(err, api.ErrInvalidDeviceTrust) ||
		strings.Contains(err.Error(), address.String()) {
		t.Fatal("an out-of-scope address was accepted or logged")
	}
	workspace.Allowed = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	if _, err := api.NewDeviceTrust([]api.WorkspaceTrust{workspace}, time.Second); err != nil {
		t.Fatalf("in-scope enrollment was rejected: %v", err)
	}
}
