package server_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/api"
)

func TestRemoteCLIUsesVerifiedServer(t *testing.T) {
	if os.Getenv("NETSTATE_TEST_OFFLINE") == "1" {
		t.Skip("the remote CLI test uses a loopback listener")
	}
	fixture := setup(t)
	makeLoopbackCertificate(t, fixture.directory)
	tokenFile := filepath.Join(fixture.directory, "token")
	writeFile(t, tokenFile, []byte(fixture.token+"\n"))
	configFile := filepath.Join(fixture.directory, "server.yaml")
	writeFile(t, configFile, []byte(fixture.config+"certificateFile: server.crt\nprivateKeyFile: server.key\n"))
	executable := filepath.Join(fixture.directory, "netstate")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", executable, "./cmd/netstate")
	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var serverLog bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&serverLog, nil))
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() {
		done <- api.Serve(ctx, fixture.service, configFile, logger, func(url string) error {
			ready <- url
			return nil
		})
	}()
	var address string
	select {
	case address = <-ready:
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			if !strings.Contains(serverLog.String(), `"stage":"tls_handshake"`) ||
				strings.Contains(serverLog.String(), "127.0.0.1") || strings.Contains(serverLog.String(), fixture.token) {
				t.Error("TLS failure was missing or included private details in the log")
			}
		}()
	case err := <-done:
		t.Fatalf("server exited at startup: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	run := func(wantExit int, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, executable, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		status := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			status = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(stderr.String(), fixture.token) {
			t.Fatal("CLI diagnostic included the token")
		}
		if status != wantExit {
			t.Fatalf("exit %d, want %d, stderr %q", status, wantExit, stderr.String())
		}
		return output
	}
	base := []string{"--server", address, "--token-file", tokenFile}
	run(7, append(slices.Clone(base), "workspaces")...)
	trusted := append(base, "--ca-file", filepath.Join(fixture.directory, "server.crt"))
	if workspaces := run(0, append(slices.Clone(trusted), "workspaces")...); !bytes.Contains(workspaces, []byte(workspaceID)) {
		t.Fatalf("workspace missing: %s", workspaces)
	}
	workspace := append(trusted, "--workspace", workspaceID)
	run(2, append(slices.Clone(workspace), "plan", "--state-dir", "unused")...)
	validated := run(0, append(slices.Clone(workspace), "validate", "--revision", "rev-1")...)
	var validation struct {
		Valid bool `json:"valid"`
	}
	if err := json.Unmarshal(validated, &validation); err != nil || !validation.Valid {
		t.Fatalf("remote validation failed: %s (%v)", validated, err)
	}

	type preview struct {
		Text string `json:"text"`
	}
	type report struct {
		Output struct {
			Previews []preview `json:"previews"`
		} `json:"output"`
	}
	type job struct {
		ID     string `json:"id"`
		Result struct {
			Output report `json:"output"`
		} `json:"result"`
	}
	submit := append(slices.Clone(workspace), "compile", "--revision", "rev-1", "--request-id", "test-compile")
	var queued, replay, finished job
	for _, step := range []struct {
		args []string
		job  *job
	}{{submit, &queued}, {submit, &replay}} {
		if err := json.Unmarshal(run(0, step.args...), step.job); err != nil || step.job.ID == "" {
			t.Fatalf("invalid compile submission: %v", err)
		}
	}
	if replay.ID != queued.ID {
		t.Fatalf("replay queued another job: %s and %s", queued.ID, replay.ID)
	}
	result := run(0, append(slices.Clone(workspace), "job", "--id", queued.ID, "--wait")...)
	if err := json.Unmarshal(result, &finished); err != nil {
		t.Fatal(err)
	}
	output := run(0, "compile", "-f", filepath.Join(fixture.directory, "netstate.yaml"), "--format", "json")
	var local report
	if err := json.Unmarshal(output, &local); err != nil {
		t.Fatal(err)
	}
	if len(local.Output.Previews) == 0 || !slices.Equal(local.Output.Previews, finished.Result.Output.Output.Previews) {
		t.Fatalf("remote result differs from local preview: %s", result)
	}
}

func makeLoopbackCertificate(t *testing.T, directory string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, BasicConstraintsValid: true, IsCA: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(directory, "server.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	writeFile(t, filepath.Join(directory, "server.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
}

func TestRemoteConnectionRefusesUnsafeConfiguration(t *testing.T) {
	fixture := setup(t)
	path := filepath.Join(fixture.directory, "token")
	writeFile(t, path, []byte(fixture.token))
	for _, address := range []string{"http://netstate.example", "https://user:token@netstate.example",
		"https://netstate.example/subpath", "https://netstate.example?token=secret", "https://netstate.example:99999"} {
		if _, err := api.NewClient(address, path, ""); !errors.Is(err, api.ErrInvalidConnection) {
			t.Errorf("unsafe URL accepted: %v", err)
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := api.NewClient("https://netstate.example", path, ""); !errors.Is(err, api.ErrInvalidConnection) {
		t.Errorf("shared token file accepted: %v", err)
	}
}

func TestRemoteConnectionDoesNotForwardRedirect(t *testing.T) {
	if os.Getenv("NETSTATE_TEST_OFFLINE") == "1" {
		t.Skip("the redirect test uses loopback listeners")
	}
	fixture := setup(t)
	path := filepath.Join(fixture.directory, "token")
	writeFile(t, path, []byte(fixture.token))
	var follow atomic.Bool
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		follow.Store(true)
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer origin.Close()
	client, err := api.NewClient(origin.URL, path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.Request(t.Context(), http.MethodGet, "workspaces", nil, "", nil)
	var rejection *api.RemoteError
	if !errors.As(err, &rejection) || rejection.Status != http.StatusFound || follow.Load() {
		t.Fatalf("redirect was not blocked: %v", err)
	}
}
