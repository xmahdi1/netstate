package driver

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xmahdi1/netstate/internal/intent"
)

func TestMockRequiresExactCapability(t *testing.T) {
	caps := (Mock{}).Capabilities()
	base := mockRenderRequest(MockDeviceName)
	if err := caps.Require(base); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*CapabilityRequest)
	}{
		{"platform", func(r *CapabilityRequest) { r.Platform = "other" }},
		{"release", func(r *CapabilityRequest) { r.OSRelease = "fixture-v2" }},
		{"feature", func(r *CapabilityRequest) { r.Feature = "vlan" }},
		{"transport", func(r *CapabilityRequest) { r.Transport = "netconf" }},
		{"operation", func(r *CapabilityRequest) { r.Operation = OperationApply }},
		{"management mode", func(r *CapabilityRequest) { r.Mode = intent.ModeAuthoritative }},
		{"missing release", func(r *CapabilityRequest) { r.OSRelease = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := base
			test.change(&request)
			if err := caps.Require(request); !errors.Is(err, ErrUnsupportedFeature) {
				t.Fatalf("got %v, want unsupported capability", err)
			}
		})
	}
	if err := (Capabilities{Render: []Feature{MockDeviceName}}).Require(base); !errors.Is(err, ErrUnsupportedFeature) {
		t.Fatalf("render summary granted capability: %v", err)
	}
}

func TestCapabilityRequiresMatchingEvidence(t *testing.T) {
	base := (Mock{}).Capabilities().Entries[0]
	missingEvidence := base
	missingEvidence.EvidenceRef = ""
	fixtureWrite := base
	fixtureWrite.Transport = "netconf"
	fixtureWrite.Operation = OperationApply
	for _, test := range []struct {
		name    string
		entries []Capability
		request CapabilityRequest
		want    ErrorCode
	}{
		{"missing evidence", []Capability{missingEvidence}, base.CapabilityRequest, ErrUnverifiedCapability},
		{"fixture write", []Capability{fixtureWrite}, fixtureWrite.CapabilityRequest, ErrUnverifiedCapability},
		{"duplicate evidence", []Capability{base, missingEvidence}, base.CapabilityRequest, ErrAmbiguousCapability},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := (Capabilities{Entries: test.entries}).Require(test.request); !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
}

type capabilityDriver struct {
	Mock
	entries []Capability
}

func (driver capabilityDriver) Capabilities() Capabilities {
	return Capabilities{Entries: driver.entries}
}

func TestRegistryRejectsInvalidCapabilityDeclarations(t *testing.T) {
	entry := (Mock{}).Capabilities().Entries[0]
	withoutEvidence := entry
	withoutEvidence.EvidenceRef = ""
	for _, test := range []struct {
		name    string
		entries []Capability
		want    ErrorCode
	}{
		{"duplicate", []Capability{entry, entry}, ErrAmbiguousCapability},
		{"unverified", []Capability{withoutEvidence}, ErrUnverifiedCapability},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewRegistry(capabilityDriver{entries: test.entries})
			if !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
}

type extensionSchemaDriver struct {
	Mock
	schemas []intent.ExtensionSchema
}

func (driver extensionSchemaDriver) ExtensionSchemas() []intent.ExtensionSchema {
	return driver.schemas
}

func TestRegistryRejectsInvalidExtensionNamespaces(t *testing.T) {
	mock := (Mock{}).ExtensionSchemas()[0]
	foreign := intent.ExtensionSchema{Namespace: "other.driver/v1"}
	for _, schemas := range [][]intent.ExtensionSchema{{foreign}, {mock, mock}} {
		if _, err := NewRegistry(extensionSchemaDriver{schemas: schemas}); !errors.Is(err, ErrInvalidExtensionSchema) {
			t.Fatalf("got %v, want invalid extension schema", err)
		}
	}
}

func TestRegistryReturnsIndependentExtensionSchemas(t *testing.T) {
	registry, err := NewRegistry(Mock{})
	if err != nil {
		t.Fatal(err)
	}
	schemas := registry.ExtensionSchemas()
	if len(schemas) != 1 || schemas[0].Namespace != "example.mock/v1alpha1" {
		t.Fatalf("unexpected schemas: %+v", schemas)
	}
	delete(schemas[0].Fields, "note")
	if !registry.ExtensionSchemas()[0].Fields["note"].Required {
		t.Fatal("mutating returned schemas changed the registry")
	}
}

func TestWorkspaceUsesRegisteredExtensionSchema(t *testing.T) {
	registry, err := NewRegistry(Mock{})
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	manifest := filepath.Join(directory, "workspace.yaml")
	if err := os.WriteFile(manifest, []byte(`apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: demo}
spec: {sources: [inventory.yaml]}
`), 0600); err != nil {
		t.Fatal(err)
	}
	inventory := filepath.Join(directory, "inventory.yaml")
	if err := os.WriteFile(inventory, []byte(`apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge}
spec: {driver: example.mock}
---
apiVersion: netstate.io/v1alpha1
kind: VendorExtension
metadata: {name: fixture}
spec:
  device: {name: edge}
  namespace: example.mock/v1alpha1
  settings: {note: demo}
`), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := intent.LoadCanonicalWorkspace(manifest, registry.ExtensionSchemas()...)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Extensions) != 1 || loaded.Extensions[0].Device != loaded.Devices[0].ID {
		t.Fatalf("unexpected extensions: %+v", loaded.Extensions)
	}
}
