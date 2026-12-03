package intent

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
)

func TestCanonicalWorkspaceMatchesAcrossFormats(t *testing.T) {
	yamlDir := t.TempDir()
	yamlManifest := writeIntentFile(t, yamlDir, "workspace.yaml", `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: test-lab}
spec:
  sources: [devices.yaml]
`)
	writeIntentFile(t, yamlDir, "devices.yaml", `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: switch, scope: west}
spec:
  driver: example.mock
  management: {address: "2001:0DB8:0000:0000:0000:0000:0000:0010"}
---
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: switch, scope: east}
spec:
  driver: example.mock
  management: {address: "::ffff:192.0.2.10"}
`)
	jsonDir := t.TempDir()
	jsonManifest := writeIntentFile(t, jsonDir, "workspace.json", `{
  "apiVersion": "netstate.io/v1alpha1",
  "kind": "Workspace",
  "metadata": {"name": "test-lab"},
  "spec": {"sources": ["east.json", "west.json"]}
}`)
	writeIntentFile(t, jsonDir, "east.json", `{
  "apiVersion": "netstate.io/v1alpha1", "kind": "Device",
  "metadata": {"name": "switch", "scope": "east"},
  "spec": {"driver": "example.mock", "management": {"address": "192.0.2.10"}}
}`)
	writeIntentFile(t, jsonDir, "west.json", `{
  "apiVersion": "netstate.io/v1alpha1", "kind": "Device",
  "metadata": {"name": "switch", "scope": "west"},
  "spec": {"driver": "example.mock", "management": {"address": "2001:db8::10"}}
}`)
	fromYAML, err := LoadCanonicalWorkspace(yamlManifest)
	if err != nil {
		t.Fatal(err)
	}
	fromJSON, err := LoadCanonicalWorkspace(jsonManifest)
	if err != nil {
		t.Fatal(err)
	}
	yamlBytes, err := json.Marshal(fromYAML)
	if err != nil {
		t.Fatal(err)
	}
	jsonBytes, err := json.Marshal(fromJSON)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(yamlBytes, jsonBytes) {
		t.Fatalf("canonical output differs:\n%s\n%s", yamlBytes, jsonBytes)
	}
	if len(fromYAML.Devices) != 2 {
		t.Fatalf("got %d devices", len(fromYAML.Devices))
	}
	first := fromYAML.Devices[0]
	wantID := ResourceID{Workspace: "test-lab", ResourceRef: ResourceRef{Kind: DeviceKind, Scope: "east", Name: "switch"}}
	if first.ID != wantID || first.ManagementAddress != netip.MustParseAddr("192.0.2.10") {
		t.Fatalf("unexpected first device: %+v", first)
	}
}

func TestCanonicalWorkspaceRejectsDuplicateIDs(t *testing.T) {
	directory := t.TempDir()
	manifest := writeManifest(t, directory, "devices.yaml")
	device := deviceYAML + "  management: {address: 192.0.2.10}\n"
	writeIntentFile(t, directory, "devices.yaml", device+"---\n"+strings.Replace(device, "192.0.2.10", "192.0.2.11", 1))
	result, err := LoadCanonicalWorkspace(manifest)
	if err == nil || !strings.Contains(err.Error(), `duplicate device "example-switch"`) || !strings.Contains(err.Error(), "workspace.json") {
		t.Fatalf("got %v, want duplicate device diagnostic", err)
	}
	if len(result.Devices) != 0 {
		t.Fatal("load returned partial canonical data")
	}
}

func TestCanonicalWorkspaceRejectsInvalidManagement(t *testing.T) {
	for _, value := range []string{`null`, `{}`, `{"address":null}`, `{"address":""}`, `{"address":"switch.example"}`, `{"address":"192.0.2.256"}`, `{"address":"192.0.2.10/24"}`, `{"address":"fe80::1%eth0"}`} {
		t.Run(value, func(t *testing.T) {
			directory := t.TempDir()
			manifest := writeManifest(t, directory, "device.json")
			device := strings.Replace(deviceJSON, `"driver":`, `"management":`+value+`,"driver":`, 1)
			writeIntentFile(t, directory, "device.json", device)
			if _, err := LoadCanonicalWorkspace(manifest); err == nil || !strings.Contains(err.Error(), "device.json") || !strings.Contains(err.Error(), "address") {
				t.Fatalf("got %v, want management address diagnostic", err)
			}
		})
	}
}

func TestCanonicalWorkspaceRejectsUnknownManagementField(t *testing.T) {
	directory := t.TempDir()
	manifest := writeManifest(t, directory, "device.json")
	device := strings.Replace(deviceJSON, `"driver":`, `"management":{"address":"192.0.2.10","extra":true},"driver":`, 1)
	writeIntentFile(t, directory, "device.json", device)
	if _, err := LoadCanonicalWorkspace(manifest); err == nil || !strings.Contains(err.Error(), "/spec/management/extra") {
		t.Fatalf("got %v, want unknown management field diagnostic", err)
	}
}

func TestCanonicalWorkspaceAllowsDeviceWithoutManagement(t *testing.T) {
	result, err := LoadCanonicalWorkspace("testdata/workspace.json")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Devices) != 1 || result.Devices[0].ManagementAddress.IsValid() || bytes.Contains(encoded, []byte("managementAddress")) {
		t.Fatalf("unexpected canonical output: %s", encoded)
	}
}
