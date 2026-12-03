package intent

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestWorkspaceFixture(t *testing.T) {
	checkRoundTrip(t, "testdata/workspace.json", ParseWorkspace, Workspace{
		Document: Document{
			APIVersion: V1Alpha1,
			Kind:       WorkspaceKind,
			Metadata:   Metadata{Name: "example-lab"},
		},
		Spec: &WorkspaceSpec{Sources: []string{"device.json"}},
	})
}

func TestDeviceFixture(t *testing.T) {
	checkRoundTrip(t, "testdata/device.json", ParseDevice, Device{
		Document: Document{
			APIVersion: V1Alpha1,
			Kind:       DeviceKind,
			Metadata:   Metadata{Name: "example-switch"},
		},
		Spec: &DeviceSpec{Driver: "example.mock"},
	})
}

func checkRoundTrip[T any](t *testing.T, path string, parse func([]byte) (T, error), want T) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed %v, want %v", got, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := parse(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, want) {
		t.Fatalf("round trip parsed %v, want %v", decoded, want)
	}
	reencoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, reencoded) {
		t.Fatalf("round trip changed %s to %s", encoded, reencoded)
	}
}

func TestParseDeviceRejectsInvalidDocuments(t *testing.T) {
	const valid = `{"apiVersion":"netstate.io/v1alpha1","kind":"Device","metadata":{"name":"example-switch"},"spec":{"driver":"example.mock"}}`
	cases := []struct {
		name string
		data string
		want string
	}{
		{"missing version", strings.Replace(valid, `"apiVersion":"netstate.io/v1alpha1",`, "", 1), "apiVersion"},
		{"unsupported version", strings.Replace(valid, "v1alpha1", "v2", 1), "apiVersion"},
		{"wrong kind", strings.Replace(valid, "Device", "Workspace", 1), "kind"},
		{"missing name", strings.Replace(valid, `"name":"example-switch"`, "", 1), "metadata.name"},
		{"invalid name", strings.Replace(valid, "example-switch", "example switch", 1), "metadata.name"},
		{"null spec", strings.Replace(valid, `{"driver":"example.mock"}`, "null", 1), "spec is required"},
		{"missing driver", strings.Replace(valid, `"driver":"example.mock"`, "", 1), "spec.driver"},
		{"invalid driver", strings.Replace(valid, "example.mock", "example..mock", 1), "spec.driver"},
		{"credential field", strings.Replace(valid, `"driver":`, `"password":"fixture", "driver":`, 1), `unknown field "password"`},
		{"extra document", valid + ` {}`, "single JSON document"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseDevice([]byte(test.data))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want error containing %q", err, test.want)
			}
		})
	}
}

func TestParseWorkspaceLeavesSourcesUnresolved(t *testing.T) {
	const data = `{"apiVersion":"netstate.io/v1alpha1","kind":"Workspace","metadata":{"name":"example-lab"},"spec":{"sources":["absent.json"]}}`
	if _, err := ParseWorkspace([]byte(data)); err != nil {
		t.Fatal(err)
	}
}

func TestParseWorkspaceRequiresName(t *testing.T) {
	const data = `{"apiVersion":"netstate.io/v1alpha1","kind":"Workspace","metadata":{},"spec":{}}`
	_, err := ParseWorkspace([]byte(data))
	if err == nil || !strings.Contains(err.Error(), "metadata.name") {
		t.Fatalf("got %v, want error for missing workspace name", err)
	}
}
