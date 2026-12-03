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
	for range 2 {
		preview, err := mock.Render(context.Background(), device.Metadata.Name, MockDeviceName)
		if want := `mock device "example-switch"`; err != nil || preview != want {
			t.Fatalf("got preview %q and error %v, want %q", preview, err, want)
		}
	}
}

func TestMockRejectsUnsupportedFeatures(t *testing.T) {
	preview, err := (Mock{}).Render(context.Background(), "example-switch", "static-route")
	if preview != "" || !errors.Is(err, ErrUnsupportedFeature) {
		t.Fatalf("got preview %q and error %v, want unsupported feature", preview, err)
	}
}

func TestMockReportsUnknownState(t *testing.T) {
	state, err := (Mock{}).Observe(context.Background())
	if state != ObservationUnknown || !errors.Is(err, ErrUnknownState) {
		t.Fatalf("got state %v and error %v, want unknown state", state, err)
	}
}

func TestMockHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mock := Mock{}
	if preview, err := mock.Render(ctx, "example-switch", MockDeviceName); preview != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("got preview %q and error %v, want cancellation", preview, err)
	}
	if state, err := mock.Observe(ctx); state != ObservationUnknown || !errors.Is(err, context.Canceled) {
		t.Fatalf("got state %v and error %v, want cancellation with unknown state", state, err)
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
