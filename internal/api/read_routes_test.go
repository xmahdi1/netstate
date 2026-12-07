package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
)

func TestReadRoutesInventory(t *testing.T) {
	server, token, rotated, other, _ := readRoutesFixture(t)
	for endpoint, status := range map[string]string{"healthz": "ok", "readyz": "ready"} {
		response := readRequest(t, server, token, "/"+endpoint, "", 200)
		if got := response.Body.String(); got != "{\"status\":\""+status+"\"}\n" {
			t.Fatalf("%s response = %s", endpoint, got)
		}
	}
	drivers := readPage[app.DriverProfile](t, readRequest(t, server, token, "/drivers?limit=1", "", 200))
	if len(drivers.Items) != 1 || drivers.Items[0].ID != "example.mock" || len(drivers.Items[0].Capabilities) == 0 || drivers.NextCursor == "" {
		t.Fatalf("unexpected driver page %+v", drivers)
	}
	nextDrivers := readPage[app.DriverProfile](t, readRequest(t, server, token, "/drivers?cursor="+drivers.NextCursor, "", 200))
	if len(nextDrivers.Items) != 2 || nextDrivers.Items[0].ID != "linux.frr" || nextDrivers.Items[1].ID != "nokia.srlinux" || nextDrivers.NextCursor != "" {
		t.Fatalf("unexpected remaining drivers %+v", nextDrivers)
	}
	workspaces := readPage[WorkspaceRevision](t, readRequest(t, server, token, "/workspaces", "", 200))
	if len(workspaces.Items) != 1 || workspaces.Items[0].ID != redWorkspace || workspaces.NextCursor != "" {
		t.Fatalf("unexpected workspace page %+v", workspaces)
	}
	path := "/workspaces/" + redWorkspace
	metadata := readRequest(t, server, token, path, "", 200)
	if metadata.Header().Get("ETag") != `"rev-1"` || !strings.Contains(metadata.Body.String(), `"revision":"rev-1"`) {
		t.Fatalf("workspace metadata = %s", metadata.Body)
	}
	readRequest(t, server, "", path, "", 401)
	readRequest(t, server, other, path, "", 404)
	readRequest(t, server, token, "/workspaces/"+blueWorkspace+"/devices", "", 404)

	response := readRequest(t, server, token, path+"/devices?limit=1", "", 200)
	first := readPage[deviceView](t, response)
	if len(first.Items) != 1 || first.Items[0].ID.Name != "alpha" || first.NextCursor == "" {
		t.Fatalf("unexpected first device page %+v", first)
	}
	for _, private := range []string{"192.0.2.10", "secret://", "management", "credentialRef", "native-port", "manifest"} {
		if strings.Contains(response.Body.String(), private) || strings.Contains(metadata.Body.String(), private) {
			t.Fatalf("inventory exposed %q", private)
		}
	}
	second := readPage[deviceView](t, readRequest(t, server, rotated, path+"/devices?cursor="+first.NextCursor, "", 200))
	if len(second.Items) != 1 || second.Items[0].ID.Name != "bravo" || second.NextCursor != "" {
		t.Fatalf("unexpected second device page %+v", second)
	}
	readRequest(t, server, other, "/drivers?cursor="+drivers.NextCursor, "", 400)
	readRequest(t, server, token, "/drivers?cursor="+first.NextCursor, "", 400)
	for _, query := range []string{"limit=0", "limit=101", "limit=&limit=1", "cursor=", "cursor=bad",
		"cursor=" + url.QueryEscape(strings.Repeat("\n", 54)), "limit=1&other=%ZZ"} {
		readRequest(t, server, token, "/drivers?"+query, "", 400)
	}
}

func TestReadRoutesValidationParity(t *testing.T) {
	server, token, _, other, revisions := readRoutesFixture(t)
	const request = `{"revision":"rev-1"}`
	validations := "/workspaces/" + redWorkspace + "/validations"
	cliReport, err := app.New("test").Validate(t.Context(), revisions[0].Manifest)
	if err != nil || !cliReport.Valid {
		t.Fatalf("expected valid workspace, %v %+v", err, cliReport)
	}
	want, err := json.Marshal(cliReport)
	if err != nil {
		t.Fatal(err)
	}
	response := readRequest(t, server, token, validations, request, 200)
	if response.Header().Get("Content-Type") != "application/json" || strings.TrimSpace(response.Body.String()) != string(want) {
		t.Fatalf("REST validation differs from the application: %s", response.Body)
	}
	// Published revisions stay fixed while the server is running.
	if err := os.WriteFile(revisions[0].Manifest, []byte("broken:"), 0o600); err != nil {
		t.Fatal(err)
	}
	readRequest(t, server, token, validations, request, 200)
	readRequest(t, server, token, validations, `{"revision":"rev-0"}`, 409)
	readRequest(t, server, other, validations, request, 404)
	for _, body := range []string{`{}`, `{"revision":null}`, `{"revision":"bad revision"}`, `{"revision":"rev-1","revision":"rev-0"}`,
		`{"revision":"rev-1","manifest":"/etc/passwd"}`, `{"revision":"rev-1"} {}`} {
		readRequest(t, server, token, validations, body, 400)
	}
	failed, err := app.New("test").Validate(t.Context(), revisions[1].Manifest)
	if err != nil || failed.Valid || len(failed.Diagnostics) == 0 {
		t.Fatalf("expected invalid workspace, %v %+v", err, failed)
	}
	for _, route := range []struct{ path, body string }{{"/validations", request}, {"/devices", ""}} {
		response := readRequest(t, server, other, "/workspaces/"+blueWorkspace+route.path, route.body, 422)
		var details problem
		if err := json.Unmarshal(response.Body.Bytes(), &details); err != nil {
			t.Fatal(err)
		}
		if response.Header().Get("Content-Type") != "application/problem+json" || details.Code != "invalid_intent" ||
			details.CorrelationID == "" || len(details.Diagnostics) != len(failed.Diagnostics) ||
			details.Diagnostics[0].Code != failed.Diagnostics[0].Code {
			t.Fatalf("unexpected validation problem %s", response.Body)
		}
		if strings.Contains(response.Body.String(), "private-value") || strings.Contains(response.Body.String(), revisions[1].Manifest) {
			t.Fatalf("validation problem contained private data")
		}
	}
}

func readRoutesFixture(t *testing.T) (*Server, string, string, string, []WorkspaceRevision) {
	t.Helper()
	auth, token, rotated, other := serverIdentity(t)
	server, err := NewServer(ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	manifest := filepath.Join(dir, "netstate.yaml")
	bad := filepath.Join(dir, "invalid.yaml")
	for path, document := range map[string]string{
		manifest: "apiVersion: netstate.io/v1alpha1\nkind: Workspace\nmetadata: {name: network}\nspec: {sources: [devices.yaml]}\n",
		bad:      "apiVersion: netstate.io/v1alpha1\nkind: Workspace\nmetadata: {name: broken}\nspec: {private-value: true}\n",
		filepath.Join(dir, "devices.yaml"): `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: bravo}
spec: {driver: nokia.srlinux}
---
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: alpha}
spec:
  driver: linux.frr
  management: {address: 192.0.2.10, credentialRef: "secret://lab/edge"}
  interfaces: {uplink: native-port}
`,
	} {
		if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	revisions := []WorkspaceRevision{
		{ID: redWorkspace, Name: "network", Revision: "rev-1", CreatedAt: now, UpdatedAt: now, Manifest: manifest},
		{ID: blueWorkspace, Name: "broken", Revision: "rev-1", CreatedAt: now, UpdatedAt: now, Manifest: bad},
	}
	if err := server.RegisterReadRoutes(t.Context(), app.New("test"), revisions); err != nil {
		t.Fatal(err)
	}
	return server, token, rotated, other, revisions
}

func readRequest(t *testing.T, server *Server, token, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	request := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.mux.ServeHTTP(response, request)
	if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s returned %d, want %d. Response %s", method, path, response.Code, status, response.Body)
	}
	return response
}

func readPage[T any](t *testing.T, response *httptest.ResponseRecorder) page[T] {
	t.Helper()
	var result page[T]
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Items == nil {
		t.Fatalf("invalid page %s, %v", response.Body, err)
	}
	return result
}
