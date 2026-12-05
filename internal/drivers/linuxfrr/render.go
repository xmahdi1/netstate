// Package linuxfrr supports Linux links and FRRouting static routes.
package linuxfrr

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

const (
	ID       intent.DriverRef = "linux.frr"
	Platform driver.Platform  = "linux-frr"
	Release  driver.OSRelease = "10.5.1-1ubuntu4.1"
)

type Driver struct{}

func (Driver) ID() intent.DriverRef { return ID }

func (Driver) Capabilities() driver.Capabilities {
	features := []driver.Feature{driver.FeatureInterface, driver.FeatureStaticRoute}
	entries := make([]driver.Capability, 0, len(features)+2)
	for _, feature := range features {
		entries = append(entries, driver.Capability{
			CapabilityRequest: driver.CapabilityRequest{
				Platform: Platform, OSRelease: Release, Transport: driver.TransportOffline,
				Feature: feature, Operation: driver.OperationRender, Mode: intent.ModeScoped,
			},
			Evidence: driver.EvidenceLab, EvidenceRef: "docs/compatibility/linux-frr-render.md",
		})
	}
	entries = append(entries,
		driver.Capability{
			CapabilityRequest: interfaceDiscovery, Evidence: driver.EvidenceLab,
			EvidenceRef: "docs/compatibility/linux-interface-observation.md",
		},
		driver.Capability{
			CapabilityRequest: routeDiscovery, Evidence: driver.EvidenceLab,
			EvidenceRef: "docs/compatibility/frr-static-route-observation.md",
		},
	)
	return driver.Capabilities{Render: features, Entries: entries}
}

func (d Driver) Render(ctx context.Context, request driver.RenderRequest) (driver.NativePreview, error) {
	if err := ctx.Err(); err != nil {
		return driver.NativePreview{}, err
	}
	if err := d.Capabilities().RequireRender(request); err != nil {
		return driver.NativePreview{}, err
	}
	var links, routes strings.Builder
	for _, link := range request.Intent.Interfaces {
		if err := ctx.Err(); err != nil {
			return driver.NativePreview{}, err
		}
		if link.Target.Device != request.Device {
			return driver.NativePreview{}, fmt.Errorf("%w: interface belongs to another device", driver.ErrUnsupportedFeature)
		}
		if err := renderInterface(&links, link); err != nil {
			return driver.NativePreview{}, err
		}
	}
	for _, route := range request.Intent.StaticRoutes {
		if err := ctx.Err(); err != nil {
			return driver.NativePreview{}, err
		}
		if route.Egress.Device != request.Device {
			return driver.NativePreview{}, fmt.Errorf("%w: route belongs to another device", driver.ErrUnsupportedFeature)
		}
		if err := renderRoute(&routes, route); err != nil {
			return driver.NativePreview{}, err
		}
	}
	var preview strings.Builder
	if links.Len() > 0 {
		preview.WriteString("# iproute2 batch\n")
		preview.WriteString(links.String())
	}
	if routes.Len() > 0 {
		preview.WriteString("# FRRouting configuration\n")
		preview.WriteString(routes.String())
	}
	return driver.NativePreview{Text: preview.String()}, nil
}

// Limit names to a single token in both command grammars and to Linux's
// 15-byte interface name limit. The alias is used for diagnostics.
var interfaceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)

func renderInterface(out *strings.Builder, link intent.CanonicalInterface) error {
	binding := link.Target.Interface
	if !interfaceName.MatchString(string(binding.Native)) {
		return fmt.Errorf("%w: interface %q has an unsupported Linux name", driver.ErrUnsupportedFeature, binding.Name)
	}
	if link.Description != nil || link.Switching != nil {
		return fmt.Errorf("%w: interface %q uses a description or switching settings", driver.ErrUnsupportedFeature, binding.Name)
	}
	if link.IPv4 != nil && link.IPv4.RoutingContext != nil {
		return fmt.Errorf("%w: interface %q uses a non-default routing context", driver.ErrUnsupportedFeature, binding.Name)
	}
	switch link.AdminState {
	case "":
	case intent.AdminUp, intent.AdminDown:
		fmt.Fprintf(out, "link set dev %s %s\n", binding.Native, link.AdminState)
	default:
		return fmt.Errorf("%w: interface %q uses an unsupported admin state", driver.ErrUnsupportedFeature, binding.Name)
	}
	if link.MTU != 0 {
		fmt.Fprintf(out, "link set dev %s mtu %d\n", binding.Native, link.MTU)
	}
	if link.IPv4 != nil {
		for _, prefix := range link.IPv4.Addresses {
			if !prefix.Addr().Is4() {
				return fmt.Errorf("%w: interface %q requires IPv4 prefixes", driver.ErrUnsupportedFeature, binding.Name)
			}
			fmt.Fprintf(out, "address add %s dev %s\n", prefix, binding.Native)
		}
	}
	return nil
}

func renderRoute(out *strings.Builder, route intent.CanonicalStaticRoute) error {
	if route.RoutingContext != nil || !route.Destination.Addr().Is4() || !route.NextHop.Is4() {
		return fmt.Errorf("%w: route %q requires a default-context IPv4 prefix and next hop", driver.ErrUnsupportedFeature, route.ID.Name)
	}
	if !interfaceName.MatchString(string(route.Egress.Interface.Native)) {
		return fmt.Errorf("%w: route %q uses an unsupported Linux interface name", driver.ErrUnsupportedFeature, route.ID.Name)
	}
	fmt.Fprintf(out, "ip route %s %s %s\n", route.Destination, route.NextHop, route.Egress.Interface.Native)
	return nil
}
