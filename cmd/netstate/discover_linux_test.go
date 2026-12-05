package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xmahdi1/netstate/internal/app"
)

func TestDiscoverDeniesTargetAndScopeBeforeCreatingState(t *testing.T) {
	const document = `{
	  "apiVersion":"netstate.io/lab-enrollment/v1alpha1",
	  "workspace":"open-lab",
	  "target":{"name":"router-a"},
	  "fingerprint":"fixture-expected-namespace",
	  "feature":"interface",
	  "resources":[{"name":"unbound","fields":["mtu"]}]
	}`
	root := t.TempDir()
	enrollment := filepath.Join(root, "lab.json")
	directory := filepath.Join(root, "missing")
	if err := os.WriteFile(enrollment, []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"router-b", "router-a"} {
		var stdout, stderr bytes.Buffer
		args := []string{"discover", "-f", "../../labs/open/intent/netstate.yaml",
			"--enrollment", enrollment, "--state-dir", directory, "--key-file", "unavailable.key", "--target", target}
		status := run(t.Context(), app.New(version), args, &stdout, &stderr)
		if status != exitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), "outside the enrollment") {
			t.Fatalf("discovery for %s = %d, %s, %s", target, status, &stdout, &stderr)
		}
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("denied discovery created state: %v", err)
	}
}
