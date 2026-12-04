package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/compiler"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/drivers/srlinux"
)

func TestWorkspaceCommands(t *testing.T) {
	t.Chdir(t.TempDir())

	const valid = "{\n  \"apiVersion\": \"netstate.io/validate/v1alpha1\",\n  \"valid\": true,\n  \"diagnostics\": []\n}\n"
	const preview = "Provisional offline previews\nexample-switch (device.yaml:1)\nmock device \"example-switch\"\n"
	for _, step := range []struct {
		args   []string
		stdout string
	}{
		{[]string{"init", "--format", "json", "example"}, "{\n  \"files\": [\n    \"example/device.yaml\",\n    \"example/netstate.yaml\"\n  ]\n}\n"},
		{[]string{"validate", "-f", "example/netstate.yaml"}, "Workspace is valid.\n"},
		{[]string{"validate", "-f", "example/netstate.yaml", "--format", "json"}, valid},
		{[]string{"compile", "-f", "example/netstate.yaml"}, preview},
		{[]string{"generate", "-f", "example/netstate.yaml", "--out", "artifacts"}, preview + "Wrote artifacts/compile.json\n"},
	} {
		checkCommand(t, step.args, exitSuccess, step.stdout, "")
	}

	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), []string{"compile", "-f", "example/netstate.yaml", "--format", "json"}, &stdout, &stderr); status != 0 || stderr.Len() != 0 {
		t.Fatalf("compile returned %d: %s", status, &stderr)
	}
	report := readTestFile(t, "artifacts/compile.json")
	if report != stdout.String() {
		t.Fatalf("report differs from CLI JSON:\n%s\n%s", report, &stdout)
	}
	info, err := os.Stat("artifacts/compile.json")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Errorf("report is accessible to other users: %s", info.Mode())
	}
	checkCommand(t, []string{"compile", "-f", "example/netstate.yaml", "--out", "artifacts"}, exitConflict, "",
		"netstate: create artifacts/compile.json: file already exists\n")
	if report != readTestFile(t, "artifacts/compile.json") {
		t.Fatal("second compile changed the existing report")
	}
}

func TestCompileLinuxFRRLab(t *testing.T) {
	manifest := filepath.Join("..", "..", "labs", "open", "intent", "netstate.yaml")
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), []string{"compile", "--format", "json", "-f", manifest}, &stdout, &stderr); status != exitSuccess {
		t.Fatalf("compile returned %d\n%s\n%s", status, &stderr, &stdout)
	}
	var report compiler.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Output == nil || !report.Output.Provisional || report.Output.Applicable ||
		len(report.Output.Previews) != 2 || len(report.Diagnostics) != 0 {
		t.Fatalf("unexpected report: %s", &stdout)
	}
	for i, route := range []string{
		"ip route 198.51.100.0/24 203.0.113.2 transit\n",
		"ip route 192.0.2.0/24 203.0.113.1 transit\n",
	} {
		preview := report.Output.Previews[i]
		if preview.Driver != linuxfrr.ID || preview.Profile.OSRelease != linuxfrr.Release ||
			!strings.Contains(preview.Text, route) {
			t.Fatalf("unexpected preview: %+v", preview)
		}
	}
}

func TestCompileSRLinuxLab(t *testing.T) {
	manifest := filepath.Join("..", "..", "labs", "srlinux", "intent", "netstate.yaml")
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), []string{"compile", "--format", "json", "-f", manifest}, &stdout, &stderr); status != exitSuccess {
		t.Fatalf("compile returned %d\n%s\n%s", status, &stderr, &stdout)
	}
	var report compiler.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Output == nil || !report.Output.Provisional || report.Output.Applicable ||
		len(report.Output.Previews) != 1 || len(report.Diagnostics) != 0 {
		t.Fatalf("unexpected report: %s", &stdout)
	}
	preview := report.Output.Previews[0]
	if preview.Driver != srlinux.ID || preview.Profile.OSRelease != srlinux.Release ||
		!strings.Contains(preview.Text, "static-routes route 198.51.100.0/24 next-hop-group netstate-v4-198-51-100-0-24\n") {
		t.Fatalf("unexpected preview: %+v", preview)
	}
}

func TestCompileMixedIPv4Lab(t *testing.T) {
	manifest := filepath.Join("..", "..", "labs", "mixed", "intent", "netstate.yaml")
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), []string{"compile", "--format", "json", "-f", manifest}, &stdout, &stderr); status != exitSuccess {
		t.Fatalf("compile returned %d\n%s\n%s", status, &stderr, &stdout)
	}
	var report compiler.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Output == nil || !report.Output.Provisional || report.Output.Applicable ||
		len(report.Output.Previews) != 2 || len(report.Diagnostics) != 0 {
		t.Fatalf("unexpected report: %s", &stdout)
	}
	linux, srl := report.Output.Previews[0], report.Output.Previews[1]
	if linux.Device.Name != "linux-edge" || linux.Driver != linuxfrr.ID ||
		!strings.Contains(linux.Text, "ip route 192.0.2.0/24 203.0.113.1 transit\n") {
		t.Fatalf("unexpected Linux/FRR preview: %+v", linux)
	}
	if srl.Device.Name != "srl-edge" || srl.Driver != srlinux.ID ||
		!strings.Contains(srl.Text, "static-routes route 198.51.100.0/24 next-hop-group netstate-v4-198-51-100-0-24\n") {
		t.Fatalf("unexpected SR Linux preview: %+v", srl)
	}
}

func TestWorkspaceErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	writeTestFile(t, "bad.yaml", "apiVersion: netstate.io/v1alpha1\nkind: Workspace\nmetadata: {name: sample}\nspec: {sources: ['../outside.yaml']}\n")
	const report = `{
  "apiVersion": "netstate.io/validate/v1alpha1",
  "valid": false,
  "diagnostics": [
    {
      "code": "invalid_input",
      "path": "/spec/sources/0",
      "file": "bad.yaml",
      "message": "bad.yaml: spec.sources[0] must be a relative file path within the workspace"
    }
  ]
}
`
	checkCommand(t, []string{"validate", "-f", "bad.yaml", "--format", "json"}, exitUsage, report, "")
	checkCommand(t, []string{"generate", "-f", "bad.yaml", "--out", "artifacts"}, exitUsage, "",
		"netstate: bad.yaml:/spec/sources/0 (invalid_input): bad.yaml: spec.sources[0] must be a relative file path within the workspace\n")
	if _, err := os.Stat("artifacts"); !os.IsNotExist(err) {
		t.Fatalf("failed compile created an output directory or lookup failed: %v", err)
	}

	writeTestFile(t, "netstate.yaml", "existing manifest")
	checkCommand(t, []string{"init"}, exitConflict, "", "netstate: create netstate.yaml: file already exists\n")
	if readTestFile(t, "netstate.yaml") != "existing manifest" {
		t.Fatal("init changed the existing manifest")
	}
	if _, err := os.Stat("device.yaml"); !os.IsNotExist(err) {
		t.Fatalf("failed init left a source file or lookup failed: %v", err)
	}
	if err := os.Symlink("missing.yaml", "device.yaml"); err != nil {
		t.Fatal(err)
	}
	checkCommand(t, []string{"init"}, exitConflict, "", "netstate: create device.yaml: file already exists\n")
	if _, err := os.Stat("missing.yaml"); !os.IsNotExist(err) {
		t.Fatalf("init followed an existing symlink or lookup failed: %v", err)
	}
}

func TestValidationWithoutRenderer(t *testing.T) {
	t.Chdir(t.TempDir())
	checkCommand(t, []string{"init"}, exitSuccess, "Created device.yaml\nCreated netstate.yaml\n", "")
	writeTestFile(t, "device.yaml", "apiVersion: netstate.io/v1alpha1\nkind: Device\nmetadata: {name: example-switch}\nspec: {driver: example.unavailable}\n")
	checkCommand(t, []string{"validate"}, exitSuccess, "Workspace is valid.\n", "")
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), []string{"compile", "--format", "json"}, &stdout, &stderr); status != exitUsage || stderr.Len() != 0 {
		t.Fatalf("compile returned %d: %s", status, &stderr)
	}
	if !bytes.Contains(stdout.Bytes(), []byte(`"code": "unknown_driver"`)) || bytes.Contains(stdout.Bytes(), []byte(`"output"`)) {
		t.Fatalf("expected a driver diagnostic without a preview:\n%s", &stdout)
	}
}

func TestSchemaCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), []string{"schema"}, &stdout, &stderr); status != exitSuccess || stderr.Len() != 0 {
		t.Fatalf("schema returned %d: %s", status, &stderr)
	}
	var schema struct {
		Draft string `json:"$schema"`
		Docs  []struct {
			Properties struct {
				Kind struct {
					Value string `json:"const"`
				} `json:"kind"`
			} `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Draft != "https://json-schema.org/draft/2020-12/schema" {
		t.Errorf("unexpected schema draft %q", schema.Draft)
	}
	var kinds []string
	for _, doc := range schema.Docs {
		kinds = append(kinds, doc.Properties.Kind.Value)
	}
	want := []string{"Workspace", "Device", "Site", "Link", "InterfaceProfile", "Segment", "RoutingInstance", "StaticRoute", "VendorExtension"}
	if !slices.Equal(kinds, want) {
		t.Errorf("schema document kinds = %v, want %v", kinds, want)
	}
}

func checkCommand(t *testing.T, args []string, status int, wantStdout, wantStderr string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if got := run(t.Context(), app.New(version), args, &stdout, &stderr); got != status || stdout.String() != wantStdout || stderr.String() != wantStderr {
		t.Fatalf("netstate %v\nstatus = %d, want %d\nstdout = %q, want %q\nstderr = %q, want %q",
			args, got, status, stdout.String(), wantStdout, stderr.String(), wantStderr)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
