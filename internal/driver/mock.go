package driver

import (
	"context"
	"fmt"

	"github.com/xmahdi1/netstate/internal/intent"
)

const (
	MockID         intent.DriverRef = "example.mock"
	MockDeviceName Feature          = "mock.device-name"
	MockPlatform   Platform         = "mock"
	MockOSRelease  OSRelease        = "fixture-v1"
)

type ObservationState = intent.ObservationState

const ObservationUnknown = intent.ObservationUnknown

// Mock produces synthetic previews and has no access to device state.
type Mock struct{}

func (Mock) ID() intent.DriverRef {
	return MockID
}

func (Mock) Capabilities() Capabilities {
	return Capabilities{
		Render: []Feature{MockDeviceName},
		Entries: []Capability{{
			CapabilityRequest: mockRenderRequest(MockDeviceName),
			Evidence:          EvidenceFixture,
			EvidenceRef:       "driver.TestMockRendersDeviceFixture",
		}},
	}
}

func (Mock) ExtensionSchemas() []intent.ExtensionSchema {
	return []intent.ExtensionSchema{{
		Namespace: "example.mock/v1alpha1",
		Fields: map[string]intent.ExtensionFieldSchema{
			"note":    {Type: intent.ExtensionString, Required: true},
			"enabled": {Type: intent.ExtensionBoolean},
			"weight":  {Type: intent.ExtensionInteger},
		},
	}}
}

func mockRenderRequest(feature Feature) CapabilityRequest {
	return CapabilityRequest{Platform: MockPlatform, OSRelease: MockOSRelease, Feature: feature, Transport: TransportOffline,
		Operation: OperationRender, Mode: intent.ModeScoped}
}

func (mock Mock) Render(ctx context.Context, device intent.Name, feature Feature) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := mock.Capabilities().Require(mockRenderRequest(feature)); err != nil {
		return "", err
	}
	return fmt.Sprintf("mock device %q", device), nil
}

// Observe reports that no device state is available in the offline mock.
func (Mock) Observe(ctx context.Context) (ObservationState, error) {
	if err := ctx.Err(); err != nil {
		return ObservationUnknown, err
	}
	return ObservationUnknown, ErrUnknownState
}
