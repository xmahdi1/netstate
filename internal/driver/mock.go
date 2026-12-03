package driver

import (
	"context"
	"fmt"

	"github.com/xmahdi1/netstate/internal/intent"
)

const (
	MockID         intent.DriverRef = "example.mock"
	MockDeviceName Feature          = "mock.device-name"
)

type ObservationState = intent.ObservationState

const ObservationUnknown = intent.ObservationUnknown

// Mock produces synthetic previews and has no access to device state.
type Mock struct{}

func (Mock) ID() intent.DriverRef {
	return MockID
}

func (Mock) Capabilities() Capabilities {
	return Capabilities{Render: []Feature{MockDeviceName}}
}

func (Mock) Render(ctx context.Context, device intent.Name, feature Feature) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if feature != MockDeviceName {
		return "", fmt.Errorf("%w: %q", ErrUnsupportedFeature, feature)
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
