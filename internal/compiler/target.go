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

func renderRequirements(desired intent.CanonicalWorkspace) map[intent.ResourceID][]renderRequirement {
	requirements := make(map[intent.ResourceID][]renderRequirement)
	for _, entry := range desired.Interfaces {
		if entry.AdminState == "" && entry.Description == nil && entry.MTU == 0 && entry.Switching == nil && entry.IPv4 == nil {
			continue
		}
		device := entry.Target.Device
		path := resourcePath(device) + "/interfaces/" + string(entry.Target.Interface.Name)
		requirements[device] = append(requirements[device], renderRequirement{"interface", path})
	}
	for _, segment := range desired.Segments {
		for _, device := range segment.Members {
			requirements[device] = append(requirements[device], renderRequirement{"segment.vlan", resourcePath(segment.ID)})
		}
	}
	for _, instance := range desired.RoutingInstances {
		requirements[instance.Device] = append(requirements[instance.Device], renderRequirement{"routing-instance", resourcePath(instance.ID)})
	}
	for _, route := range desired.StaticRoutes {
		device := route.Egress.Device
		requirements[device] = append(requirements[device], renderRequirement{"static-route", resourcePath(route.ID)})
	}
	for _, extension := range desired.Extensions {
		feature := driver.Feature("extension:" + extension.Namespace)
		requirements[extension.Device] = append(requirements[extension.Device], renderRequirement{feature, resourcePath(extension.ID)})
	}
	return requirements
}
