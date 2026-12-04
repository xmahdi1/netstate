package intent

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const profileManifest = `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: test-lab}
spec:
  sources: [inventory.yaml, profiles.yaml]
  defaults:
    interfaces: {adminState: down, description: workspace}
`

const profileBase = `apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: base}
spec:
  adminState: up
  description: inherited
`

const profileChild = `apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: uplinks}
spec:
  extends: [{name: base}]
  description: profile
  targets:
    - {device: {name: edge-a, scope: floor}, interface: uplink, description: ""}
    - {device: {name: edge-b}, interface: uplink}
`

const profileTarget = `apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: spare}
spec:
  targets:
    - {device: {name: edge-b}, interface: spare}
`

func TestInterfaceProfilePrecedenceAndOrdering(t *testing.T) {
	profiles := []string{profileBase, profileChild, profileTarget}
	first, err := loadProfileFixture(t, profileManifest, strings.Join(profiles, "---\n"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(profiles)
	second, err := loadProfileFixture(t, strings.Replace(profileManifest, "inventory.yaml, profiles.yaml", "profiles.yaml, inventory.yaml", 1), strings.Join(profiles, "---\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("reordering sources and profile documents changed canonical output")
	}
	if len(first.Interfaces) != 3 {
		t.Fatalf("got %d interfaces, want three explicit targets", len(first.Interfaces))
	}
	for i, want := range []struct {
		device Name
		alias  Name
		state  AdminState
		text   string
	}{
		{"edge-b", "spare", AdminDown, "workspace"},
		{"edge-b", "uplink", AdminUp, "profile"},
		{"edge-a", "uplink", AdminUp, ""},
	} {
		got := first.Interfaces[i]
		if got.Target.Device.Name != want.device || got.Target.Interface.Name != want.alias || got.AdminState != want.state ||
			got.Description == nil || *got.Description != want.text {
			t.Fatalf("interface %d: got %+v, want %+v", i, got, want)
		}
	}
	encoded, err := json.Marshal(first.Interfaces[2])
	if err != nil || !strings.Contains(string(encoded), `"description":""`) {
		t.Fatalf("explicit empty description was lost: %s (%v)", encoded, err)
	}
}

func TestInterfaceProfileConflictNamesBothSources(t *testing.T) {
	cases := []struct {
		name     string
		explicit bool
	}{
		{"profile defaults", false},
		{"explicit targets", true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			manifest := writeIntentFile(t, directory, "workspace.yaml", strings.Replace(profileManifest, "profiles.yaml", "east.yaml, west.json", 1))
			writeIntentFile(t, directory, "inventory.yaml", inventoryYAML)
			yamlProfile := strings.Replace(profileTarget, "name: spare", "name: east", 1)
			jsonSettings := `"adminState":"down","targets":[{"device":{"name":"edge-b"},"interface":"spare"}]`
			if test.explicit {
				yamlProfile = strings.Replace(yamlProfile, "interface: spare}", "interface: spare, adminState: up}", 1)
				jsonSettings = `"targets":[{"device":{"name":"edge-b"},"interface":"spare","adminState":"down"}]`
			} else {
				yamlProfile = strings.Replace(yamlProfile, "  targets:", "  adminState: up\n  targets:", 1)
			}
			writeIntentFile(t, directory, "east.yaml", "# East policy\n"+yamlProfile)
			writeIntentFile(t, directory, "west.json", "\n\n"+`{"apiVersion":"netstate.io/v1alpha1","kind":"InterfaceProfile","metadata":{"name":"west"},"spec":{`+jsonSettings+`}}`)

			result, err := LoadCanonicalWorkspace(manifest)
			if err == nil || !strings.Contains(err.Error(), "conflicting adminState assignments") ||
				!strings.Contains(err.Error(), "east.yaml:2") || !strings.Contains(err.Error(), "west.json:3") || len(result.Interfaces) != 0 {
				t.Fatalf("got %v, want conflict with both source locations", err)
			}
		})
	}
}

func TestInterfaceProfileCoalescesMatchingAssignments(t *testing.T) {
	profile := strings.Replace(profileTarget, "  targets:", "  adminState: up\n  targets:", 1)
	result, err := loadProfileFixture(t, profileManifest, profile+"---\n"+strings.Replace(profile, "name: spare", "name: spare-also", 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Interfaces) != 1 || result.Interfaces[0].AdminState != AdminUp {
		t.Fatalf("got %+v, want one interface with matching assignments", result.Interfaces)
	}
}

func TestInterfaceProfileRejectsInvalidComposition(t *testing.T) {
	secondParent := strings.Replace(profileBase, "name: base", "name: other", 1)
	secondParent = strings.Replace(secondParent, "adminState: up", "adminState: down", 1)
	cases := []struct{ name, profiles, want string }{
		{"cycle", strings.Replace(profileBase, "spec:\n", "spec:\n  extends: [{name: uplinks}]\n", 1) + "---\n" + profileChild, "profile inheritance cycle"},
		{"missing parent", profileChild, `unknown parent profile "base"`},
		{"missing target", strings.Replace(profileTarget, "name: edge-b", "name: missing", 1), `unknown device "missing"`},
		{"bad value", strings.Replace(profileBase, "adminState: up", "adminState: unknown", 1), "adminState must be up or down"},
		{"null", strings.Replace(profileBase, "description: inherited", "description: null", 1), "explicit null is not supported"},
		{"duplicate", profileBase + "---\n" + profileBase, `duplicate profile "base"`},
		{"conflicting parents", profileBase + "---\n" + secondParent + "---\n" + strings.Replace(profileChild, "extends: [{name: base}]", "extends: [{name: base}, {name: other}]", 1), "conflicting adminState assignments"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadProfileFixture(t, profileManifest, test.profiles)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func loadProfileFixture(t *testing.T, manifest, profiles string) (CanonicalWorkspace, error) {
	t.Helper()
	directory := t.TempDir()
	path := writeIntentFile(t, directory, "workspace.yaml", manifest)
	writeIntentFile(t, directory, "inventory.yaml", inventoryYAML)
	writeIntentFile(t, directory, "profiles.yaml", profiles)
	return LoadCanonicalWorkspace(path)
}
