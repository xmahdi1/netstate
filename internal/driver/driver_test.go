package driver

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/xmahdi1/netstate/internal/intent"
)

func TestMockRendersDeviceFixture(t *testing.T) {
	data, err := os.ReadFile("../intent/testdata/device.json")
	if err != nil {
		t.Fatal(err)
	}
	device, err := intent.ParseDevice(data)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := NewRegistry(Mock{})
	if err != nil {
		t.Fatal(err)
	}
	mock, err := registry.Lookup(device.Spec.Driver)
	if err != nil {
		t.Fatal(err)
	}
	if features := mock.Capabilities().Render; !slices.Equal(features, []Feature{MockDeviceName}) {
		t.Fatalf("got render capabilities %v, want only %q", features, MockDeviceName)
	}
	renderer, ok := mock.(Renderer)
	if !ok {
		t.Fatal("mock did not register a renderer")
	}
	request := RenderRequest{
		Device:  intent.ResourceID{Workspace: "fixture", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: device.Metadata.Name}},
		Profile: Profile{Platform: MockPlatform, OSRelease: MockOSRelease, Transport: TransportOffline},
		Mode:    intent.ModeScoped,
	}
	preview, err := renderer.Render(t.Context(), request)
	if want := `mock device "example-switch"`; err != nil || preview.Text != want {
		t.Fatalf("got preview %q and error %v, want %q", preview.Text, err, want)
	}
}

func TestMockReportsUnknownState(t *testing.T) {
	observation, err := (Mock{}).Observe(t.Context(), ObservationRequest{}, nil)
	if len(observation.Fields) != 0 || !errors.Is(err, ErrUnknownState) {
		t.Fatalf("got observation %v and error %v, want unknown state", observation, err)
	}
}

func TestMockHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mock := Mock{}
	if observation, err := mock.Observe(ctx, ObservationRequest{}, nil); len(observation.Fields) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("got observation %v and error %v, want cancellation with unknown state", observation, err)
	}
}

func TestRegistryRejectsDuplicates(t *testing.T) {
	registry, err := NewRegistry(Mock{}, Mock{})
	if !errors.Is(err, ErrDuplicateDriver) {
		t.Fatalf("got %v, want duplicate driver", err)
	}
	if driver, err := registry.Lookup(MockID); driver != nil || !errors.Is(err, ErrUnknownDriver) {
		t.Fatalf("failed registration left driver %v and error %v, want unknown driver", driver, err)
	}
}
