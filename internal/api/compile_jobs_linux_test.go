package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/compiler"
	"github.com/xmahdi1/netstate/internal/state"
)

const compilePath = "/api/v1/workspaces/" + redWorkspace + "/compilations"

func TestCompileJobsMatchLocalPreview(t *testing.T) {
	server, workers, revision, token, other := compileJobFixture(t)
	want, err := app.New("test").Compile(t.Context(), revision.Manifest, compiler.Options{})
	if err != nil || want.Output == nil || len(want.Output.Previews) != 2 {
		t.Fatalf("local compile failed: %v %+v", err, want.Diagnostics)
	}
	const body = `{"revision":"rev-1"}`
	accepted := jobRequest(t, server, token, compilePath, "compile-1", body, 202)
	location := accepted.Header().Get("Location")
	if !strings.HasPrefix(location, "/api/v1/workspaces/"+redWorkspace+"/jobs/") {
		t.Fatalf("job location = %s", location)
	}
	replayed := jobRequest(t, server, token, compilePath, "compile-1", body, 202)
	if replayed.Header().Get("Location") != location {
		t.Fatal("duplicate submission created another job")
	}
	jobRequest(t, server, token, compilePath, "compile-1", body+" ", 409)
	jobRequest(t, server, token, compilePath, "compile-2", `{"revision":"rev-0"}`, 409)
	jobRequest(t, server, "", compilePath, "compile-1", body, 401)
	jobRequest(t, server, other, compilePath, "compile-1", body, 404)
	jobRequest(t, server, other, location, "", "", 404)
	jobRequest(t, server, token, compilePath, "", body, 400)
	for _, invalid := range []string{
		`{"revision":"rev-1","targets":null}`, `{"revision":"rev-1","targets":[]}`,
		`{"revision":"rev-1","targets":[{"name":"linux-edge","endpoint":"192.0.2.9"}]}`,
		`{"revision":"rev-1","targets":[{"name":"linux-edge","scope":null}]}`,
		`{"revision":"rev-1","targets":[{"name":"linux-edge"},{"name":"linux-edge"}]}`,
		`{"revision":"rev-1","manifest":"/tmp/local-intent"}`,
	} {
		jobRequest(t, server, token, compilePath, "bad-request", invalid, 400)
	}
	selected := jobRequest(t, server, token, compilePath, "compile-one",
		`{"revision":"rev-1","targets":[{"name":"linux-edge"}]}`, 202).Header().Get("Location")
	// A running server uses the registered revision, even if the source changes.
	if err := os.WriteFile(revision.Manifest, []byte("broken:"), 0o600); err != nil {
		t.Fatal(err)
	}
	startJobWorkers(t, workers)
	result := awaitJob(t, server, token, location, state.JobSucceeded)
	var report compileReportView
	if result.Result == nil || result.Result.Kind != state.JobCompilation ||
		json.Unmarshal(result.Result.Output, &report) != nil || report.Output == nil ||
		!report.Output.Provisional || report.Output.Applicable || len(report.Output.Previews) != 2 {
		t.Fatalf("unexpected result %+v", result)
	}
	for i, got := range report.Output.Previews {
		local := want.Output.Previews[i]
		if got.Device != local.Device || got.Driver != local.Driver || got.Profile != local.Profile || got.Text != local.Text {
			t.Fatalf("preview %d does not match local compile", i)
		}
	}
	for _, excluded := range []string{`"desired"`, `"source"`, "credentialRef", "secret://", "192.0.2.10", revision.Manifest} {
		if strings.Contains(string(result.Result.Output), excluded) {
			t.Fatalf("remote preview exposed %q", excluded)
		}
	}
	single := awaitJob(t, server, token, selected, state.JobSucceeded)
	report = compileReportView{}
	if single.Result == nil || json.Unmarshal(single.Result.Output, &report) != nil || report.Output == nil ||
		len(report.Output.Previews) != 1 || report.Output.Previews[0].Device.Name != "linux-edge" {
		t.Fatalf("unexpected selected target result %+v", single)
	}
	events := readPage[jobEventView](t, jobRequest(t, server, token, location+"/events?limit=1", "", "", 200))
	if len(events.Items) != 1 || events.Items[0].State != state.JobQueued || events.NextCursor == "" {
		t.Fatalf("events = %+v", events)
	}
	rest := readPage[jobEventView](t, jobRequest(t, server, token, location+"/events?cursor="+events.NextCursor, "", "", 200))
	if len(rest.Items) != 2 || rest.Items[0].State != state.JobRunning || rest.Items[1].State != state.JobSucceeded {
		t.Fatalf("remaining events = %+v", rest)
	}
}

func TestQueuedCompileRejectsChangedRevisionAfterRegistration(t *testing.T) {
	server, _, revision, token, _ := compileJobFixture(t)
	const body = `{"revision":"rev-1"}`
	accepted := jobRequest(t, server, token, compilePath, "compile-old", body, 202)
	location := accepted.Header().Get("Location")
	network := filepath.Join(filepath.Dir(revision.Manifest), "network.yaml")
	data, err := os.ReadFile(network)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(network, []byte(strings.Replace(string(data), "192.0.2.10", "192.0.2.20", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewServer(ServerConfig{}, server.authorizer)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.RegisterReadRoutes(t.Context(), app.New("test"), []WorkspaceRevision{revision}); err != nil {
		t.Fatal(err)
	}
	workers, err := restarted.RegisterJobRoutes(server.jobRoutes.store)
	if err != nil {
		t.Fatal(err)
	}
	replay := jobRequest(t, restarted, token, compilePath, "compile-old", body, 202)
	if replay.Header().Get("Location") != location {
		t.Fatal("replay did not return the original job")
	}
	startJobWorkers(t, workers)
	failed := awaitJob(t, restarted, token, location, state.JobFailed)
	if failed.Problem == nil || failed.Problem.Code != "revision_conflict" || failed.Result != nil {
		t.Fatalf("stale job = %+v", failed)
	}
}

func compileJobFixture(t *testing.T) (*Server, *app.JobWorkers, WorkspaceRevision, string, string) {
	t.Helper()
	auth, token, _, other := serverIdentity(t)
	server, err := NewServer(ServerConfig{}, auth)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	for _, file := range []string{"netstate.yaml", "network.yaml"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "labs", "mixed", "intent", file))
		if err != nil {
			t.Fatal(err)
		}
		if file == "network.yaml" {
			data = []byte(strings.Replace(string(data), "  driver: linux.frr\n",
				"  driver: linux.frr\n  management: {address: 192.0.2.10, credentialRef: 'secret://lab/example'}\n", 1))
		}
		if err := os.WriteFile(filepath.Join(directory, file), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	revision := WorkspaceRevision{
		ID: redWorkspace, Name: "mixed-ipv4", Revision: "rev-1", CreatedAt: now, UpdatedAt: now,
		Manifest: filepath.Join(directory, "netstate.yaml"),
	}
	if err := server.RegisterReadRoutes(t.Context(), app.New("test"), []WorkspaceRevision{revision}); err != nil {
		t.Fatal(err)
	}
	queue, err := state.OpenJobStore(t.Context(), filepath.Join(directory, "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queue.Close() })
	workers, err := server.RegisterJobRoutes(queue)
	if err != nil {
		t.Fatal(err)
	}
	return server, workers, revision, token, other
}

func jobRequest(t *testing.T, server *Server, token, path, key, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.mux.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s %s returned %d, want %d. Response %s", method, path, response.Code, status, response.Body)
	}
	return response
}

func startJobWorkers(t *testing.T, workers *app.JobWorkers) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- workers.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func awaitJob(t *testing.T, server *Server, token, path string, want state.JobState) jobView {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		response := jobRequest(t, server, token, path, "", "", 200)
		var job jobView
		if err := json.Unmarshal(response.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		if job.State == want {
			return job
		}
		if (job.State != state.JobQueued && job.State != state.JobRunning) || time.Now().After(deadline) {
			t.Fatalf("job state = %s, want %s. Response %s", job.State, want, response.Body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
