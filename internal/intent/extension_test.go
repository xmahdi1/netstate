package intent

import (
	"reflect"
	"strings"
	"testing"
)

const vendorExtensionFixture = `---
apiVersion: netstate.io/v1alpha1
kind: VendorExtension
metadata: {name: edge-payload}
spec:
  device: {name: edge}
  namespace: example.mock/v1alpha1
  settings: {note: "fixture", enabled: false, weight: 0}
`

func fixtureExtensionSchema() ExtensionSchema {
	return ExtensionSchema{Namespace: "example.mock/v1alpha1", Fields: map[string]ExtensionFieldSchema{
		"note":    {Type: ExtensionString, Required: true},
		"enabled": {Type: ExtensionBoolean},
		"weight":  {Type: ExtensionInteger},
	}}
}

func TestVendorExtensionKeepsTypedValuesSeparateFromCore(t *testing.T) {
	schema := fixtureExtensionSchema()
	schema.Fields["adminState"] = ExtensionFieldSchema{Type: ExtensionString}
	extension := strings.Replace(vendorExtensionFixture, "weight: 0", "weight: 0, adminState: down", 1)
	result, err := loadExtensionFixture(t, networkInventory+extension, schema)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := loadExtensionFixture(t, networkInventory)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Extensions) != 1 {
		t.Fatalf("got %d extensions, want one", len(result.Extensions))
	}
	entry := result.Extensions[0]
	settings := entry.Settings
	if entry.Device != result.Devices[0].ID || len(settings) != 4 || settings[0].Name != "adminState" ||
		settings[0].String == nil || *settings[0].String != "down" || settings[1].Boolean == nil || *settings[1].Boolean ||
		settings[3].Integer == nil || *settings[3].Integer != 0 {
		t.Fatalf("unexpected typed extension values: %+v", entry)
	}
	result.Extensions = nil
	baseline.Extensions = nil
	if !reflect.DeepEqual(result, baseline) {
		t.Fatal("extension changed core intent")
	}
}

func TestVendorExtensionRejectsInvalidSettings(t *testing.T) {
	cases := []struct{ name, old, updated, want string }{
		{"foreign driver", "example.mock/v1alpha1", "other.driver/v1alpha1", "does not belong to"},
		{"missing schema version", "example.mock/v1alpha1", "example.mock/v2", "unsupported extension namespace"},
		{"invalid namespace", "example.mock/v1alpha1", "example.mock", "must contain a driver ID and version"},
		{"missing device", "device: {name: edge}", "device: {name: absent}", `unknown device "absent"`},
		{"implicit core field", "weight: 0", "management: {mode: authoritative}", `unknown extension field "management"`},
		{"core override", "  settings:", "  management: {mode: authoritative}\n  settings:", `unknown field "management"`},
		{"incorrect type", "weight: 0", "weight: 1.5", `field "weight" must be integer`},
		{"whole float", "weight: 0", "weight: 1.0", `field "weight" must be integer`},
		{"null", "enabled: false", "enabled: null", `field "enabled" does not allow null`},
		{"required field", `note: "fixture", `, "", `missing required extension field "note"`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input := strings.Replace(vendorExtensionFixture, test.old, test.updated, 1)
			if _, err := loadExtensionFixture(t, networkInventory+input, fixtureExtensionSchema()); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestVendorExtensionRejectsConflictingDeclarations(t *testing.T) {
	if _, err := loadExtensionFixture(t, networkInventory+vendorExtensionFixture); err == nil || !strings.Contains(err.Error(), "unsupported extension namespace") {
		t.Fatalf("got %v, want unsupported extension namespace without registered schema", err)
	}
	duplicate := strings.Replace(vendorExtensionFixture, "name: edge-payload", "name: alternate-payload", 1)
	if _, err := loadExtensionFixture(t, networkInventory+vendorExtensionFixture+duplicate, fixtureExtensionSchema()); err == nil || !strings.Contains(err.Error(), "both use namespace") {
		t.Fatalf("got %v, want duplicate namespace on device rejected", err)
	}
	if _, err := loadExtensionFixture(t, networkInventory+vendorExtensionFixture, fixtureExtensionSchema(), fixtureExtensionSchema()); err == nil || !strings.Contains(err.Error(), "duplicate extension schema") {
		t.Fatalf("got %v, want duplicate schema rejected", err)
	}
}

func loadExtensionFixture(t *testing.T, data string, schemas ...ExtensionSchema) (CanonicalWorkspace, error) {
	t.Helper()
	directory := t.TempDir()
	manifest := writeManifest(t, directory, "intent.yaml")
	writeIntentFile(t, directory, "intent.yaml", data)
	return LoadCanonicalWorkspace(manifest, schemas...)
}
