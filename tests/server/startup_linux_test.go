package server_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/api"
	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/state"
)

const workspaceID = "6610337f-9f8c-46ea-beb0-f3da95a78632"

type fixture struct {
	directory string
	config    string
	token     string
	service   app.Service
}

func setup(t *testing.T) fixture {
	t.Helper()
	directory := t.TempDir()
	service := app.New("test")
	if _, err := service.Init(t.Context(), directory); err != nil {
		t.Fatal(err)
	}
	var secret [32]byte
	rand.Read(secret[:])
	digest := sha256.Sum256(secret[:])
	return fixture{
		directory: directory, token: base64.RawURLEncoding.EncodeToString(secret[:]), service: service,
		config: fmt.Sprintf(`apiVersion: netstate.io/server/v1alpha1
listen: 127.0.0.1:0
jobsDir: jobs
identities:
  - id: tester
    tokenDigests: ["%x"]
    global: ["server:read"]
    workspaces:
      %s: [viewer]
workspaces:
  - id: %s
    name: example-lab
    revision: rev-1
    manifest: netstate.yaml
`, digest, workspaceID, workspaceID),
	}
}

func TestInvalidServerConfiguration(t *testing.T) {
	fixture := setup(t)
	tests := map[string]string{
		"unknown field":   fixture.config + "token: super-secret-value\n",
		"unknown version": strings.Replace(fixture.config, "v1alpha1", "unknown", 1),
		"duplicate key":   fixture.config + "listen: 127.0.0.1:0\n",
		"multiple docs":   fixture.config + "---\n{}\n",
		"YAML anchor":     strings.Replace(fixture.config, "jobsDir: jobs", "jobsDir: &a jobs", 1),
		"no external TLS": strings.Replace(fixture.config, "127.0.0.1:0", "0.0.0.0:0", 1),
		"missing TLS key": fixture.config + "certificateFile: missing.crt\n",
		"missing keyFile": fixture.config + "    stateDir: .\n",
		"wrong grant ID":  strings.Replace(fixture.config, workspaceID, "6110337f-9f8c-46ea-beb0-f3da95a78632", 1),
	}
	for name, config := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(fixture.directory, "server.yaml")
			writeFile(t, path, []byte(config))
			err := api.Serve(t.Context(), fixture.service, path, nil, func(string) error {
				t.Error("invalid configuration reached the listener")
				return errors.New("stop")
			})
			if !errors.Is(err, api.ErrInvalidServerConfig) || strings.Contains(err.Error(), "super-secret-value") {
				t.Fatalf("unsafe or unexpected diagnostic: %v", err)
			}
			if _, err := os.Stat(filepath.Join(fixture.directory, "jobs")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid configuration opened the job queue: %v", err)
			}
		})
	}
}

func TestServeAuthenticatesAndReleasesState(t *testing.T) {
	if os.Getenv("NETSTATE_TEST_OFFLINE") == "1" {
		t.Skip("the server test uses a loopback listener")
	}
	fixture := setup(t)
	stateDir := filepath.Join(fixture.directory, "state")
	store, err := state.Open(t.Context(), stateDir, "example-lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var key [32]byte
	rand.Read(key[:])
	writeFile(t, filepath.Join(fixture.directory, "state.key"), key[:])
	path := filepath.Join(fixture.directory, "server.yaml")
	writeFile(t, path, []byte(fixture.config+"    stateDir: state\n    keyFile: state.key\n"))

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ready := make(chan string, 1)
	var serveErr error
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		serveErr = api.Serve(ctx, fixture.service, path, nil, func(url string) error {
			ready <- url
			return nil
		})
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	var base string
	select {
	case base = <-ready:
	case <-stopped:
		t.Fatalf("server exited at startup: %v", serveErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	store, err = state.OpenExisting(ctx, stateDir, "example-lab")
	if store != nil {
		store.Close()
	}
	if !errors.Is(err, state.ErrBusy) {
		t.Fatalf("expected the server to own workspace writes: %v", err)
	}

	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	request := func(method, path, token, body string, status int) (http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "startup-compile")
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		result, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s %s: got status %d and %s (%v)", method, path, response.StatusCode, result, err)
		}
		return response.Header, result
	}
	request("GET", "/api/v1/workspaces", "", "", http.StatusUnauthorized)
	_, result := request("GET", "/api/v1/workspaces", fixture.token, "", http.StatusOK)
	if !strings.Contains(string(result), workspaceID) || !strings.Contains(string(result), "rev-1") {
		t.Fatalf("configured workspace missing: %s", result)
	}
	headers, _ := request("POST", "/api/v1/workspaces/"+workspaceID+"/compilations",
		fixture.token, `{"revision":"rev-1"}`, http.StatusAccepted)
	for {
		_, result := request("GET", headers.Get("Location"), fixture.token, "", http.StatusOK)
		var job struct {
			State state.JobState `json:"state"`
		}
		if err := json.Unmarshal(result, &job); err != nil {
			t.Fatal(err)
		}
		if job.State == state.JobSucceeded {
			break
		}
		if job.State != state.JobQueued && job.State != state.JobRunning {
			t.Fatalf("compile did not succeed: %s", result)
		}
		time.Sleep(250 * time.Millisecond)
	}

	cancel()
	<-stopped
	if serveErr != nil {
		t.Fatal(serveErr)
	}
	store, err = state.OpenExisting(t.Context(), stateDir, "example-lab")
	if err != nil {
		t.Fatalf("workspace writes did not return after shutdown: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	jobs, err := state.OpenJobStore(t.Context(), filepath.Join(fixture.directory, "jobs"))
	if err != nil {
		t.Fatalf("job queue stayed open after shutdown: %v", err)
	}
	if err := jobs.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
