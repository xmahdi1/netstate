package driver

import (
	"context"
	"fmt"

	"github.com/xmahdi1/netstate/internal/intent"
)

// Renderer produces a deterministic native preview without a device connection.
type Renderer interface {
	Render(context.Context, RenderRequest) (NativePreview, error)
}

// DeviceIntent contains the canonical configuration for one target. Drivers
// treat borrowed slices and their contents as read-only.
type DeviceIntent struct {
	Interfaces       []intent.CanonicalInterface
	Segments         []intent.CanonicalSegment
	RoutingInstances []intent.CanonicalRoutingInstance
	StaticRoutes     []intent.CanonicalStaticRoute
	Extensions       []intent.CanonicalExtension
}

type RenderRequest struct {
	Device  intent.ResourceID
	Profile Profile
	Mode    intent.ManagementMode
	Intent  DeviceIntent
}

// NativePreview is review output. It carries no authority to make changes.
type NativePreview struct {
	Text string
}

func ExtensionFeature(namespace intent.ExtensionNamespace) Feature {
	return Feature("extension:" + namespace)
}

// RequireRender checks coverage for all resources in the render request.
func (capabilities Capabilities) RequireRender(request RenderRequest) error {
	if request.Profile.Transport != TransportOffline {
		return fmt.Errorf("%w: rendering requires the offline transport", ErrUnsupportedFeature)
	}
	tuple := CapabilityRequest{
		Platform: request.Profile.Platform, OSRelease: request.Profile.OSRelease,
		Transport: request.Profile.Transport, Operation: OperationRender, Mode: request.Mode,
	}
	features := make([]Feature, 0, 4+len(request.Intent.Extensions))
	if len(request.Intent.Interfaces) != 0 {
		features = append(features, FeatureInterface)
	}
	if len(request.Intent.Segments) != 0 {
		features = append(features, FeatureVLAN)
	}
	if len(request.Intent.RoutingInstances) != 0 {
		features = append(features, FeatureRouting)
	}
	if len(request.Intent.StaticRoutes) != 0 {
		features = append(features, FeatureStaticRoute)
	}
	for _, extension := range request.Intent.Extensions {
		features = append(features, ExtensionFeature(extension.Namespace))
	}
	if len(features) == 0 {
		// An inventory-only preview still requires a verified offline profile.
		for _, entry := range capabilities.Entries {
			tuple.Feature = entry.Feature
			if tuple == entry.CapabilityRequest {
				return capabilities.Require(tuple)
			}
		}
		return fmt.Errorf("%w: no matching offline rendering profile", ErrUnsupportedFeature)
	}
	for _, feature := range features {
		tuple.Feature = feature
		if err := capabilities.Require(tuple); err != nil {
			return err
		}
	}
	return nil
}
