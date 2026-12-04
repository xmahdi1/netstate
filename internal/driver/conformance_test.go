package driver_test

import (
	"errors"
	"testing"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/driver/conformance"
	"github.com/xmahdi1/netstate/internal/intent"
)

func TestMockRenderContract(t *testing.T) {
	request := driver.RenderRequest{
		Device:  intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}},
		Profile: driver.Profile{Platform: driver.MockPlatform, OSRelease: driver.MockOSRelease, Transport: driver.TransportOffline},
		Mode:    intent.ModeScoped,
	}
	unsupported := request
	unsupported.Intent.StaticRoutes = []intent.CanonicalStaticRoute{{}}
	conformance.CheckRender(t, driver.Mock{}, conformance.RenderFixture{
		Request: request, Unsupported: unsupported, WantText: `mock device "edge"`,
	})
}

// descriptorOnly can advertise operations without implementing any of them.
type descriptorOnly struct {
	entries []driver.Capability
}

func (d descriptorOnly) ID() intent.DriverRef { return "fixture.incomplete" }

func (d descriptorOnly) Capabilities() driver.Capabilities {
	return driver.Capabilities{Entries: d.entries}
}

func TestRegistryRejectsIncompleteOperations(t *testing.T) {
	for _, operation := range []driver.Operation{
		driver.OperationRender, driver.OperationDiscover, driver.OperationPlan,
		driver.OperationApply, driver.OperationVerify, driver.OperationRecover,
	} {
		t.Run(string(operation), func(t *testing.T) {
			entry := driver.Capability{
				CapabilityRequest: driver.CapabilityRequest{
					Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-wire",
					Feature: driver.FeatureStaticRoute, Operation: operation, Mode: intent.ModeScoped,
				},
				Evidence: driver.EvidenceLab, EvidenceRef: "synthetic-entry",
			}
			if operation == driver.OperationRender {
				entry.Transport = driver.TransportOffline
				entry.Evidence = driver.EvidenceFixture
			}
			_, err := driver.NewRegistry(descriptorOnly{entries: []driver.Capability{entry}})
			if !errors.Is(err, driver.ErrIncompleteDriver) {
				t.Fatalf("got %v, want incomplete driver", err)
			}
		})
	}
}
