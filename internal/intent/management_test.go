package intent

import (
	"reflect"
	"strings"
	"testing"
)

const managementManifest = `apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: test-lab}
spec:
  sources: [network.yaml]
`

const manageWAN = `      - device: {name: edge}
        resource: {kind: Interface, name: wan}
        fields: [description]
`

func TestWorkspaceManagementDefaultsToScopedAndPreserve(t *testing.T) {
	result, err := loadManagementFixture(t, "")
	if err != nil {
		t.Fatal(err)
	}
	want := CanonicalManagement{Mode: ModeScoped, Deletion: DeletionPreserve}
	if !reflect.DeepEqual(result.Management, want) {
		t.Fatalf("got %+v, want explicit scoped defaults without inferred ownership", result.Management)
	}
}

func TestWorkspaceManagementKeepsAdoptionSeparate(t *testing.T) {
	const policy = `  management:
    deletion: explicit
    ownership:
      - device: {name: edge}
        resource: {kind: Segment, name: users}
        fields: [vlanId]
    adopt:
      - device: {name: edge}
        resource: {kind: Interface, name: wan}
        fields: [mtu, description]
`
	result, err := loadManagementFixture(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	management := result.Management
	if management.Mode != ModeScoped || management.Deletion != DeletionExplicit || len(management.Ownership) != 1 || len(management.Adopt) != 1 {
		t.Fatalf("unexpected management intent: %+v", management)
	}
	adoption := management.Adopt[0]
	if adoption.Device != result.Devices[0].ID || adoption.Resource.Kind != InterfaceKind ||
		!reflect.DeepEqual(adoption.Fields, []ManagedField{"description", "mtu"}) {
		t.Fatalf("unexpected adoption: %+v", adoption)
	}
	other, err := loadManagementFixture(t, strings.Replace(policy, "[mtu, description]", "[description, mtu]", 1))
	if err != nil || !reflect.DeepEqual(result, other) {
		t.Fatalf("field ordering changed canonical intent: %v", err)
	}
}

func TestAuthoritativeBoundaryCanNameOmittedResource(t *testing.T) {
	const policy = `  management:
    mode: authoritative
    boundaries:
      - device: {name: edge}
        resource: {kind: StaticRoute, name: retired-route}
        fields: [destination, nextHop]
`
	result, err := loadManagementFixture(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	management := result.Management
	if management.Mode != ModeAuthoritative || management.Deletion != DeletionPreserve || len(management.Boundaries) != 1 ||
		management.Boundaries[0].Resource.Name != "retired-route" || len(result.StaticRoutes) != 2 {
		t.Fatalf("unexpected authoritative intent: %+v", management)
	}
	prune, err := loadManagementFixture(t, strings.Replace(policy, "    boundaries:", "    deletion: prune\n    boundaries:", 1))
	if err != nil || prune.Management.Deletion != DeletionPrune || len(prune.StaticRoutes) != len(result.StaticRoutes) {
		t.Fatalf("prune policy affected desired routes: %v", err)
	}
}

func TestManagementRejectsOverlapAndUnknownFields(t *testing.T) {
	const ownership = "  management:\n    ownership:\n"
	const authority = "  management:\n    mode: authoritative\n    boundaries:\n"
	cases := []struct{ name, policy, want string }{
		{"overlap", ownership + manageWAN + manageWAN, "ownership[1] overlaps ownership[0]"},
		{"overlap with adoption", ownership + manageWAN + "    adopt:\n" + manageWAN, "adopt[0] overlaps ownership[0]"},
		{"overlapping boundaries", authority + manageWAN + manageWAN, "boundaries[1] overlaps boundaries[0]"},
		{"unbounded authority", "  management: {mode: authoritative}\n", "requires at least one explicit boundary"},
		{"scoped boundary", "  management:\n    boundaries:\n" + manageWAN, "boundaries require authoritative mode"},
		{"wildcard field", ownership + strings.Replace(manageWAN, "[description]", `["*"]`, 1), `unsupported managed field "*"`},
		{"unknown field", ownership + strings.Replace(manageWAN, "[description]", "[deleteWhenUnknown]", 1), `unsupported managed field "deleteWhenUnknown"`},
		{"unknown setting", "  management: {deleteWhenUnknown: true}\n", `unknown field "deleteWhenUnknown"`},
		{"invalid deletion policy", "  management: {deletion: all}\n", "deletion must be preserve, explicit, or prune"},
		{"missing device", ownership + strings.Replace(manageWAN, "name: edge", "name: missing", 1), `unknown device "missing"`},
		{"credentials", ownership + strings.Replace(manageWAN, "kind: Interface, name: wan", "kind: Device, name: edge", 1), `unsupported managed resource kind "Device"`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result, err := loadManagementFixture(t, test.policy)
			if err == nil || !strings.Contains(err.Error(), test.want) || result.Management.Mode != "" {
				t.Fatalf("got %v and %+v, want %q without partial management intent", err, result.Management, test.want)
			}
		})
	}
}

func loadManagementFixture(t *testing.T, policy string) (CanonicalWorkspace, error) {
	t.Helper()
	directory := t.TempDir()
	manifest := writeIntentFile(t, directory, "workspace.yaml", managementManifest+policy)
	writeIntentFile(t, directory, "network.yaml", networkInventory)
	return LoadCanonicalWorkspace(manifest)
}
