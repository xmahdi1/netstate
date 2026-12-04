package intent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const deviceYAML = `apiVersion: netstate.io/v1alpha1
kind: Device
metadata:
  name: example-switch
spec:
  driver: example.mock
`

const deviceJSON = `{"apiVersion":"netstate.io/v1alpha1","kind":"Device","metadata":{"name":"example-switch"},"spec":{"driver":"example.mock"}}`

func TestLoadWorkspaceWithMixedSources(t *testing.T) {
	directory := t.TempDir()
	manifest := writeIntentFile(t, directory, "netstate.yaml", `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: example-lab}
spec:
  sources:
    - inventory/devices.yaml
    - other.json
`)
	writeIntentFile(t, directory, "inventory/devices.yaml", deviceYAML+"---\n"+strings.Replace(deviceYAML, "example-switch", "example-router", 1))
	writeIntentFile(t, directory, "other.json", strings.Replace(deviceJSON, "example-switch", "example-firewall", 1))
	result, err := LoadWorkspace(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if result.Workspace.Metadata.Name != "example-lab" {
		t.Fatalf("got workspace name %q", result.Workspace.Metadata.Name)
	}
	var names []Name
	for _, device := range result.Devices {
		names = append(names, device.Metadata.Name)
		if device.Spec.Driver != "example.mock" {
			t.Fatalf("got driver %q", device.Spec.Driver)
		}
	}
	if want := []Name{"example-switch", "example-router", "example-firewall"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("got device names %v, want %v", names, want)
	}
	parsed, err := ParseDevice([]byte(deviceJSON))
	if err != nil || !reflect.DeepEqual(result.Devices[0], parsed) {
		t.Fatalf("YAML and JSON decoded differently: %v", err)
	}
}

func TestLoadWorkspaceRejectsInvalidSourceDocuments(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		content string
		want    string
	}{
		{"malformed JSON", "device.json", `{"kind":`, "invalid JSON"},
		{"JSON duplicate field", "device.json", strings.Replace(deviceJSON, `"name":`, `"name":"first", "n\u0061me":`, 1), "duplicate"},
		{"JSON unknown field", "device.json", strings.Replace(deviceJSON, `"driver":`, `"extra":true,"driver":`, 1), "/spec/extra"},
		{"JSON mismatched case", "device.json", strings.Replace(deviceJSON, `"name":`, `"Name":`, 1), "/metadata/Name"},
		{"JSON nesting limit", "device.json", strings.Repeat("[", maxDepth+1) + "0" + strings.Repeat("]", maxDepth+1), "nesting"},
		{"malformed YAML", "device.yaml", `metadata: [`, "document 1"},
		{"empty YAML", "device.yaml", "# comment\n", "expected a YAML document"},
		{"empty YAML document", "device.yaml", "---\n", "apiVersion"},
		{"YAML duplicate field", "device.yaml", strings.Replace(deviceYAML, "name:", "name: earlier\n  \"name\":", 1), "duplicate key"},
		{"YAML unknown field", "device.yaml", deviceYAML + "  extra: true\n", "/spec/extra"},
		{"YAML wrong scalar type", "device.yaml", strings.Replace(deviceYAML, "example-switch", "123", 1), "/metadata/name"},
		{"YAML nesting limit", "device.yaml", strings.Repeat("[", maxDepth+1) + "0" + strings.Repeat("]", maxDepth+1), "depth"},
		{"YAML alias", "device.yaml", strings.Replace(deviceYAML, "example-switch", "&name example-switch", 1) + "  other: *name\n", "alias"},
		{"YAML merge", "device.yaml", deviceYAML + "  <<: {driver: example.mock}\n", "string key"},
		{"YAML include tag", "device.yaml", strings.Replace(deviceYAML, "example.mock", "!include other.yaml", 1), "unsupported YAML tag"},
		{"unsupported version", "device.yaml", strings.Replace(deviceYAML, "v1alpha1", "v9", 1), "apiVersion"},
		{"oversized input", "device.json", strings.Repeat(" ", maxFileBytes) + deviceJSON, "file exceeds"},
		{"second document invalid", "device.yaml", deviceYAML + "---\n" + strings.Replace(deviceYAML, "example-switch", "bad name", 1), "document 2: metadata.name"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			manifest := writeManifest(t, directory, test.file)
			writeIntentFile(t, directory, test.file, test.content)
			result, err := LoadWorkspace(manifest)
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), test.file) {
				t.Fatalf("got %v, want diagnostic with %q and %q", err, test.file, test.want)
			}
			if !reflect.DeepEqual(result, LoadedWorkspace{}) {
				t.Fatal("load returned partial data")
			}
		})
	}
}

func TestLoadWorkspaceRejectsNonlocalSources(t *testing.T) {
	for _, path := range []string{"../outside.json", "dir/../device.json", "/outside.json", "https://example.invalid/device.json", `dir\device.json`, "C:/device.json"} {
		t.Run(path, func(t *testing.T) {
			manifest := writeManifest(t, t.TempDir(), path)
			if _, err := LoadWorkspace(manifest); err == nil || !strings.Contains(err.Error(), "workspace.json: spec.sources[0]") {
				t.Fatalf("got %v, want manifest source path diagnostic", err)
			}
		})
	}
}

func TestLoadWorkspaceRejectsSymlinkEscape(t *testing.T) {
	directory := t.TempDir()
	manifest := writeManifest(t, directory, "outside.json")
	target := writeIntentFile(t, t.TempDir(), "device.json", deviceJSON)
	relative, err := filepath.Rel(directory, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(relative, filepath.Join(directory, "outside.json")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := LoadWorkspace(manifest); err == nil || !strings.Contains(err.Error(), "outside.json") {
		t.Fatalf("got %v, want diagnostic for escaping source", err)
	}
}

func TestLoadWorkspaceRejectsMultipleManifestDocuments(t *testing.T) {
	const workspace = "apiVersion: netstate.io/v1alpha1\nkind: Workspace\nmetadata: {name: example-lab}\nspec: {}\n"
	manifest := writeIntentFile(t, t.TempDir(), "netstate.yml", workspace+"---\n"+workspace)
	if _, err := LoadWorkspace(manifest); err == nil || !strings.Contains(err.Error(), "single YAML document") {
		t.Fatalf("got %v, want single-document diagnostic", err)
	}
}

func TestLoadWorkspaceResourceLimits(t *testing.T) {
	t.Run("source count", func(t *testing.T) {
		directory := t.TempDir()
		manifest := writeManifestSources(t, directory, slices.Repeat([]string{"missing.json"}, maxSourceFiles+1))
		assertLoadLimit(t, manifest, "/spec/sources", "spec.sources exceeds")
	})
	t.Run("total bytes", func(t *testing.T) {
		directory := t.TempDir()
		content := strings.Repeat(" ", maxFileBytes-len(deviceJSON)) + deviceJSON
		writeIntentFile(t, directory, "device.json", content)
		manifest := writeManifest(t, directory, "device.json")
		if _, err := LoadWorkspace(manifest); err != nil {
			t.Fatalf("source exactly at file limit was rejected: %v", err)
		}
		manifest = writeManifestSources(t, directory, slices.Repeat([]string{"device.json"}, maxWorkspaceBytes/maxFileBytes))
		assertLoadLimit(t, manifest, "", "workspace exceeds")
	})
}

func assertLoadLimit(t *testing.T, manifest, path, message string) {
	t.Helper()
	result, err := LoadWorkspace(manifest)
	var input *InputError
	if !errors.As(err, &input) || input.Path != path || !strings.Contains(err.Error(), message) {
		t.Fatalf("got %v, want %q at %q", err, message, path)
	}
	if !reflect.DeepEqual(result, LoadedWorkspace{}) {
		t.Fatal("load returned partial data")
	}
}

func writeManifest(t *testing.T, directory, source string) string {
	t.Helper()
	return writeManifestSources(t, directory, []string{source})
}

func writeManifestSources(t *testing.T, directory string, sources []string) string {
	t.Helper()
	data, err := json.Marshal(Workspace{
		Document: Document{APIVersion: V1Alpha1, Kind: WorkspaceKind, Metadata: Metadata{Name: "test-lab"}},
		Spec:     &WorkspaceSpec{Sources: sources},
	})
	if err != nil {
		t.Fatal(err)
	}
	return writeIntentFile(t, directory, "workspace.json", string(data))
}

func writeIntentFile(t *testing.T, directory, name, content string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
