package intent

import (
	"strings"
	"testing"
)

const inventoryYAML = `apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge-a, scope: floor}
spec:
  driver: example.mock
  management:
    address: 192.0.2.10
    credentialRef: secret://lab/edge-a
  site: {name: rack}
  interfaces: {uplink: Ethernet1, spare: Ethernet2}
---
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge-b}
spec:
  driver: example.mock
  site: {name: rack}
  interfaces: {uplink: Ethernet1, spare: Ethernet2}
---
apiVersion: netstate.io/v1alpha1
kind: Link
metadata: {name: edge-link}
spec:
  endpoints:
    - {device: {name: edge-a, scope: floor}, interface: uplink}
    - {device: {name: edge-b}, interface: uplink}
---
apiVersion: netstate.io/v1alpha1
kind: Site
metadata: {name: rack}
spec:
  parent: {name: region}
---
apiVersion: netstate.io/v1alpha1
kind: Site
metadata: {name: region}
spec: {}
`

func TestCanonicalInventoryResolvesReferences(t *testing.T) {
	result, err := loadInventoryFixture(t, inventoryYAML)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Devices) != 2 || len(result.Sites) != 2 || len(result.Links) != 1 {
		t.Fatalf("unexpected inventory: %+v", result)
	}
	rack := result.Sites[0]
	if rack.ID.Name != "rack" || rack.Parent == nil || *rack.Parent != result.Sites[1].ID {
		t.Fatalf("wrong rack parent: %+v", rack)
	}
	a := result.Devices[1]
	if a.ID.Name != "edge-a" || a.Site == nil || *a.Site != rack.ID || a.CredentialRef != "secret://lab/edge-a" {
		t.Fatalf("wrong device inventory: %+v", a)
	}
	if len(a.Interfaces) != 2 || a.Interfaces[0] != (InterfaceBinding{Name: "spare", Native: "Ethernet2"}) {
		t.Fatalf("wrong interface bindings: %+v", a.Interfaces)
	}
	endpoints := result.Links[0].Endpoints
	if endpoints[0].Device != result.Devices[0].ID || endpoints[1].Device != a.ID ||
		endpoints[1].Interface != (InterfaceBinding{Name: "uplink", Native: "Ethernet1"}) {
		t.Fatalf("wrong endpoints: %+v", endpoints)
	}
}

func TestCanonicalInventoryRejectsInvalidReferences(t *testing.T) {
	const secondEndpoint = "    - {device: {name: edge-b}, interface: uplink}\n"
	const secondLink = `---
apiVersion: netstate.io/v1alpha1
kind: Link
metadata: {name: second-link}
spec:
  endpoints:
    - {device: {name: edge-a, scope: floor}, interface: uplink}
    - {device: {name: edge-b}, interface: spare}
`
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"missing device", strings.Replace(inventoryYAML, secondEndpoint, "    - {device: {name: missing}, interface: uplink}\n", 1), `unknown device "missing"`},
		{"implicit target", strings.Replace(inventoryYAML, secondEndpoint, "    - {interface: uplink}\n", 1), "expected an explicit Device name"},
		{"missing device scope", strings.Replace(inventoryYAML, "device: {name: edge-a, scope: floor}", "device: {name: edge-a}", 1), `unknown device "edge-a"`},
		{"missing interface", strings.Replace(inventoryYAML, secondEndpoint, "    - {device: {name: edge-b}, interface: missing}\n", 1), `unknown interface "missing"`},
		{"missing endpoint", strings.Replace(inventoryYAML, secondEndpoint, "", 1), "exactly two endpoints"},
		{"self link", strings.Replace(inventoryYAML, secondEndpoint, "    - {device: {name: edge-a, scope: floor}, interface: spare}\n", 1), "different devices"},
		{"invalid binding", strings.Replace(inventoryYAML, "spare: Ethernet2", `spare: "Ethernet 2"`, 1), `invalid binding for interface "spare"`},
		{"duplicate binding", strings.Replace(inventoryYAML, "spare: Ethernet2", "spare: Ethernet1", 1), "same native interface"},
		{"missing site", strings.Replace(inventoryYAML, "site: {name: rack}", "site: {name: missing}", 1), `unknown site "missing"`},
		{"missing parent", strings.Replace(inventoryYAML, "parent: {name: region}", "parent: {name: missing}", 1), `unknown parent site "missing"`},
		{"site cycle", strings.Replace(inventoryYAML, "spec: {}", "spec: {parent: {name: rack}}", 1), "site parent cycle"},
		{"reused endpoint", inventoryYAML + secondLink, `already used by link "edge-link"`},
		{"duplicate link", inventoryYAML + strings.Replace(secondLink, "second-link", "edge-link", 1), `duplicate link "edge-link"`},
		{"duplicate site", strings.Replace(inventoryYAML, "metadata: {name: region}", "metadata: {name: rack}", 1), `duplicate site "rack"`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result, err := loadInventoryFixture(t, test.yaml)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
			if len(result.Devices) != 0 || len(result.Sites) != 0 || len(result.Links) != 0 {
				t.Fatal("load returned partial inventory")
			}
		})
	}
}

func TestInventoryRejectsInlineCredentials(t *testing.T) {
	const value = "synthetic-password"
	for _, test := range []struct{ field, diagnostic string }{
		{"password: " + value, `unknown field "password"`},
		{"credentialRef: " + value, "credentialRef must be a secret:// reference"},
	} {
		t.Run(test.diagnostic, func(t *testing.T) {
			input := strings.Replace(inventoryYAML, "credentialRef: secret://lab/edge-a", test.field, 1)
			_, err := loadInventoryFixture(t, input)
			if err == nil || !strings.Contains(err.Error(), test.diagnostic) || strings.Contains(err.Error(), value) {
				t.Fatalf("got %v, want redacted diagnostic %q", err, test.diagnostic)
			}
		})
	}
}

func TestInventoryAllowsRedundantPhysicalLinks(t *testing.T) {
	result, err := loadInventoryFixture(t, inventoryYAML+`---
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge-c}
spec:
  driver: example.mock
  interfaces: {first: Ethernet1, second: Ethernet2}
---
apiVersion: netstate.io/v1alpha1
kind: Link
metadata: {name: alternate-a}
spec:
  endpoints:
    - {device: {name: edge-a, scope: floor}, interface: spare}
    - {device: {name: edge-c}, interface: first}
---
apiVersion: netstate.io/v1alpha1
kind: Link
metadata: {name: alternate-b}
spec:
  endpoints:
    - {device: {name: edge-b}, interface: spare}
    - {device: {name: edge-c}, interface: second}
`)
	if err != nil || len(result.Links) != 3 {
		t.Fatalf("got %d links and error %v, want three valid links", len(result.Links), err)
	}
}

func loadInventoryFixture(t *testing.T, data string) (CanonicalWorkspace, error) {
	t.Helper()
	directory := t.TempDir()
	manifest := writeManifest(t, directory, "inventory.yaml")
	writeIntentFile(t, directory, "inventory.yaml", data)
	return LoadCanonicalWorkspace(manifest)
}
