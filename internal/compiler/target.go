package compiler

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

type selectedTarget struct {
	device  intent.CanonicalDevice
	profile *Profile
}

func selectTargets(desired intent.CanonicalWorkspace, choices []Target) ([]selectedTarget, []Diagnostic) {
	profiles := make(map[intent.ResourceID]*Profile, len(choices))
	known := make(map[intent.ResourceID]struct{}, len(desired.Devices))
	for _, device := range desired.Devices {
		known[device.ID] = struct{}{}
	}
	var diagnostics []Diagnostic
	for _, choice := range choices {
		id := intent.ResourceID{Workspace: desired.ID.Name, ResourceRef: intent.ResourceRef{
			Kind: intent.DeviceKind, Scope: choice.Device.Scope, Name: choice.Device.Name,
		}}
		if _, exists := known[id]; !exists {
			err := fmt.Errorf("unknown target %q in scope %q", id.Name, id.Scope)
			diagnostics = append(diagnostics, diagnostic(CodeUnknownTarget, resourcePath(id), err))
			continue
		}
		if _, duplicate := profiles[id]; duplicate {
			err := fmt.Errorf("duplicate target %q in scope %q", id.Name, id.Scope)
			diagnostics = append(diagnostics, diagnostic(CodeDuplicateTarget, resourcePath(id), err))
			continue
		}
		profiles[id] = choice.Profile
	}
	if len(diagnostics) != 0 {
		slices.SortFunc(diagnostics, func(a, b Diagnostic) int {
			return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Code, b.Code))
		})
		return nil, diagnostics
	}
	targets := make([]selectedTarget, 0, len(desired.Devices))
	for _, device := range desired.Devices {
		profile, selected := profiles[device.ID]
		if len(choices) == 0 || selected {
			targets = append(targets, selectedTarget{device: device, profile: profile})
		}
	}
	return targets, nil
}

type renderRequirement struct {
	feature driver.Feature
	path    string
}

type renderInput struct {
	intent       driver.DeviceIntent
	requirements []renderRequirement
}

func renderInputs(desired intent.CanonicalWorkspace) map[intent.ResourceID]*renderInput {
	inputs := make(map[intent.ResourceID]*renderInput)
	referencedSegments := make(map[intent.ResourceID]map[intent.ResourceID]struct{})
	forDevice := func(device intent.ResourceID) *renderInput {
		if inputs[device] == nil {
			inputs[device] = &renderInput{}
		}
		return inputs[device]
	}
	for _, entry := range desired.Interfaces {
		if entry.AdminState == "" && entry.Description == nil && entry.MTU == 0 && entry.Switching == nil && entry.IPv4 == nil {
			continue
		}
		device := entry.Target.Device
		path := resourcePath(device) + "/interfaces/" + string(entry.Target.Interface.Name)
		target := forDevice(device)
		target.intent.Interfaces = append(target.intent.Interfaces, entry)
		target.requirements = append(target.requirements, renderRequirement{driver.FeatureInterface, path})
		if switching := entry.Switching; switching != nil {
			segments := switching.AllowedSegments
			if switching.AccessSegment != nil {
				segments = []intent.ResourceID{*switching.AccessSegment}
			}
			for _, segment := range segments {
				if referencedSegments[segment] == nil {
					referencedSegments[segment] = make(map[intent.ResourceID]struct{})
				}
				referencedSegments[segment][device] = struct{}{}
			}
		}
	}
	for _, segment := range desired.Segments {
		addSegment := func(device intent.ResourceID) {
			target := forDevice(device)
			local := segment
			local.Members = []intent.ResourceID{device}
			target.intent.Segments = append(target.intent.Segments, local)
			target.requirements = append(target.requirements, renderRequirement{driver.FeatureVLAN, resourcePath(segment.ID)})
		}
		for _, device := range segment.Members {
			addSegment(device)
		}
		if len(segment.Members) == 0 {
			for device := range referencedSegments[segment.ID] {
				addSegment(device)
			}
		}
	}
	for _, instance := range desired.RoutingInstances {
		target := forDevice(instance.Device)
		target.intent.RoutingInstances = append(target.intent.RoutingInstances, instance)
		target.requirements = append(target.requirements, renderRequirement{driver.FeatureRouting, resourcePath(instance.ID)})
	}
	for _, route := range desired.StaticRoutes {
		target := forDevice(route.Egress.Device)
		target.intent.StaticRoutes = append(target.intent.StaticRoutes, route)
		target.requirements = append(target.requirements, renderRequirement{driver.FeatureStaticRoute, resourcePath(route.ID)})
	}
	for _, extension := range desired.Extensions {
		target := forDevice(extension.Device)
		target.intent.Extensions = append(target.intent.Extensions, extension)
		target.requirements = append(target.requirements, renderRequirement{driver.ExtensionFeature(extension.Namespace), resourcePath(extension.ID)})
	}
	return inputs
}
