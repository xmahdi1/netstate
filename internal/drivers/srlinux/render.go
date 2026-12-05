// Package srlinux supports a scoped subset of Nokia SR Linux configuration.
package srlinux

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

const (
	ID       intent.DriverRef = "nokia.srlinux"
	Platform driver.Platform  = "srlinux-ixr-d3"
	Release  driver.OSRelease = "25.10.5-111"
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
			Evidence: driver.EvidenceLab, EvidenceRef: "docs/compatibility/srlinux-render.md",
		})
	}
	entries = append(entries,
		driver.Capability{
			CapabilityRequest: interfaceDiscovery, Evidence: driver.EvidenceLab,
			EvidenceRef: "docs/compatibility/srlinux-interface-observation.md",
		},
		driver.Capability{
			CapabilityRequest: routeDiscovery, Evidence: driver.EvidenceLab,
			EvidenceRef: "docs/compatibility/srlinux-static-route-observation.md",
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
	var preview strings.Builder
	for _, link := range request.Intent.Interfaces {
		if err := ctx.Err(); err != nil {
			return driver.NativePreview{}, err
		}
		if link.Target.Device != request.Device {
			return driver.NativePreview{}, fmt.Errorf("%w: interface belongs to another device", driver.ErrUnsupportedFeature)
		}
		if err := renderInterface(&preview, link); err != nil {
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
		if err := renderRoute(&preview, route, request.Intent.Interfaces); err != nil {
			return driver.NativePreview{}, err
		}
	}
	return driver.NativePreview{Text: preview.String()}, nil
}

// This profile uses the non-breakout names of the 32 QSFP ports in slot 1.
var portName = regexp.MustCompile(`^ethernet-1/([1-9]|[12][0-9]|3[0-2])$`)

func renderInterface(out *strings.Builder, link intent.CanonicalInterface) error {
	binding := link.Target.Interface
	if !portName.MatchString(string(binding.Native)) {
		return fmt.Errorf("%w: interface %q requires an IXR-D3 Ethernet port", driver.ErrUnsupportedFeature, binding.Name)
	}
	if link.Description != nil || link.Switching != nil || link.MTU != 0 {
		return fmt.Errorf("%w: interface %q uses a description, MTU, or switching settings", driver.ErrUnsupportedFeature, binding.Name)
	}
	if link.IPv4 != nil && link.IPv4.RoutingContext != nil {
		return fmt.Errorf("%w: interface %q uses a non-default routing context", driver.ErrUnsupportedFeature, binding.Name)
	}
	switch link.AdminState {
	case "":
	case intent.AdminUp:
		fmt.Fprintf(out, "set / interface %s admin-state enable\n", binding.Native)
	case intent.AdminDown:
		fmt.Fprintf(out, "set / interface %s admin-state disable\n", binding.Native)
	default:
		return fmt.Errorf("%w: interface %q uses an unsupported admin state", driver.ErrUnsupportedFeature, binding.Name)
	}
	if link.IPv4 == nil {
		return nil
	}
	port := binding.Native
	fmt.Fprintf(out, "set / interface %s subinterface 0 admin-state enable\n", port)
	fmt.Fprintf(out, "set / interface %s subinterface 0 type routed\n", port)
	fmt.Fprintf(out, "set / interface %s subinterface 0 ipv4 admin-state enable\n", port)
	for _, prefix := range link.IPv4.Addresses {
		if !prefix.Addr().Is4() {
			return fmt.Errorf("%w: interface %q requires IPv4 prefixes", driver.ErrUnsupportedFeature, binding.Name)
		}
		fmt.Fprintf(out, "set / interface %s subinterface 0 ipv4 address %s\n", port, prefix)
	}
	fmt.Fprintf(out, "set / network-instance default interface %s.0\n", port)
	return nil
}

func renderRoute(out *strings.Builder, route intent.CanonicalStaticRoute, interfaces []intent.CanonicalInterface) error {
	if route.RoutingContext != nil || !route.Destination.Addr().Is4() || !route.NextHop.Is4() {
		return fmt.Errorf("%w: route %q requires a default-context IPv4 prefix and next hop", driver.ErrUnsupportedFeature, route.ID.Name)
	}
	// SR Linux resolves IPv4 gateways by address. Check that the native lookup
	// implied by this intent agrees with the canonical egress.
	if !resolvesOver(route.NextHop, route.Egress, interfaces) {
		return fmt.Errorf("%w: route %q must resolve through its selected interface", driver.ErrUnsupportedFeature, route.ID.Name)
	}
	prefix := route.Destination.Masked()
	group := fmt.Sprintf("netstate-v4-%s-%d", strings.ReplaceAll(prefix.Addr().String(), ".", "-"), prefix.Bits())
	fmt.Fprintf(out, "set / network-instance default next-hop-groups group %s admin-state enable\n", group)
	fmt.Fprintf(out, "set / network-instance default next-hop-groups group %s nexthop 0 ip-address %s\n", group, route.NextHop)
	fmt.Fprintf(out, "set / network-instance default next-hop-groups group %s nexthop 0 resolve false\n", group)
	fmt.Fprintf(out, "set / network-instance default static-routes route %s admin-state enable\n", prefix)
	fmt.Fprintf(out, "set / network-instance default static-routes route %s next-hop-group %s\n", prefix, group)
	return nil
}

func resolvesOver(gateway netip.Addr, egress intent.CanonicalEndpoint, interfaces []intent.CanonicalInterface) bool {
	var best intent.CanonicalEndpoint
	bits, ambiguous := -1, false
	for _, link := range interfaces {
		if link.IPv4 == nil {
			continue
		}
		for _, prefix := range link.IPv4.Addresses {
			if !prefix.Contains(gateway) {
				continue
			}
			if prefix.Bits() > bits {
				best, bits, ambiguous = link.Target, prefix.Bits(), false
			} else if prefix.Bits() == bits && best != link.Target {
				ambiguous = true
			}
		}
	}
	return bits >= 0 && !ambiguous && best == egress
}
