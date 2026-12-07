// Package compiler produces offline previews from canonical workspace intent.
package compiler

import (
	"context"
	"errors"
	"fmt"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

const ReportVersion = "netstate.io/compile/v1alpha1"

type Profile = driver.Profile

type Target struct {
	Device  intent.NamedReference
	Profile *Profile
}

type Options struct {
	Targets []Target
}

type Report struct {
	APIVersion  string       `json:"apiVersion"`
	Diagnostics []Diagnostic `json:"diagnostics"`
	Output      *Output      `json:"output,omitempty"`
}

type Output struct {
	Desired     intent.CanonicalWorkspace `json:"desired"`
	Previews    []Preview                 `json:"previews"`
	Provisional bool                      `json:"provisional"`
	Applicable  bool                      `json:"applicable"`
}

type Preview struct {
	Device  intent.ResourceID     `json:"device"`
	Driver  intent.DriverRef      `json:"driver"`
	Profile Profile               `json:"profile"`
	Source  intent.SourceLocation `json:"source"`
	Text    string                `json:"text"`
}

// Workspace holds the result of reading and validating an intent bundle.
type Workspace struct {
	Source      intent.LoadedWorkspace
	Desired     intent.CanonicalWorkspace
	Diagnostics []Diagnostic
}

func Prepare(ctx context.Context, registry driver.Registry, filename string) Workspace {
	loaded, desired, diagnostics := loadIntent(ctx, registry, filename)
	return Workspace{Source: loaded, Desired: desired, Diagnostics: diagnostics}
}

// Validate checks workspace syntax and semantics without rendering previews.
func Validate(ctx context.Context, registry driver.Registry, filename string) []Diagnostic {
	_, diagnostics := InspectWorkspace(ctx, registry, filename)
	return diagnostics
}

// InspectWorkspace provides validated, canonical intent without rendering.
func InspectWorkspace(ctx context.Context, registry driver.Registry, filename string) (intent.CanonicalWorkspace, []Diagnostic) {
	workspace := Prepare(ctx, registry, filename)
	return workspace.Desired, workspace.Diagnostics
}

// Compile loads a workspace, checks the selected targets, and renders local previews.
func Compile(ctx context.Context, registry driver.Registry, filename string, options Options) Report {
	return CompileWorkspace(ctx, registry, Prepare(ctx, registry, filename), options)
}

// CompileWorkspace renders a previously loaded workspace without rereading files.
func CompileWorkspace(ctx context.Context, registry driver.Registry, workspace Workspace, options Options) Report {
	report := Report{APIVersion: ReportVersion, Diagnostics: []Diagnostic{}}
	if len(workspace.Diagnostics) != 0 {
		report.Diagnostics = workspace.Diagnostics
		return report
	}
	desired := workspace.Desired
	targets, diagnostics := selectTargets(desired, options.Targets)
	if len(diagnostics) != 0 {
		report.Diagnostics = diagnostics
		return report
	}
	inputs := renderInputs(desired)
	output := Output{Desired: desired, Previews: make([]Preview, 0, len(targets)), Provisional: true}
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			report.Diagnostics = append(report.Diagnostics, diagnostic(CodeCanceled, resourcePath(target.device.ID), err))
			break
		}
		preview, failures := renderTarget(ctx, registry, target, inputs[target.device.ID], desired.Management.Mode)
		if len(failures) != 0 {
			report.Diagnostics = append(report.Diagnostics, failures...)
			continue
		}
		preview.Source = workspace.Source.DeviceSource(target.device.ID)
		output.Previews = append(output.Previews, preview)
	}
	if len(report.Diagnostics) == 0 {
		report.Output = &output
	}
	return report
}

func loadIntent(ctx context.Context, registry driver.Registry, filename string) (intent.LoadedWorkspace, intent.CanonicalWorkspace, []Diagnostic) {
	if err := ctx.Err(); err != nil {
		return intent.LoadedWorkspace{}, intent.CanonicalWorkspace{}, []Diagnostic{diagnostic(CodeCanceled, "/", err)}
	}
	loaded, err := intent.LoadWorkspace(filename)
	if err != nil {
		return intent.LoadedWorkspace{}, intent.CanonicalWorkspace{}, []Diagnostic{inputDiagnostic(CodeInvalidInput, filename, err)}
	}
	desired, err := loaded.Canonicalize(registry.ExtensionSchemas()...)
	if err != nil {
		return intent.LoadedWorkspace{}, intent.CanonicalWorkspace{}, []Diagnostic{inputDiagnostic(CodeInvalidIntent, filename, err)}
	}
	if err := ctx.Err(); err != nil {
		return intent.LoadedWorkspace{}, intent.CanonicalWorkspace{}, []Diagnostic{diagnostic(CodeCanceled, "/", err)}
	}
	return loaded, desired, []Diagnostic{}
}

func renderTarget(ctx context.Context, registry driver.Registry, target selectedTarget, input *renderInput, mode intent.ManagementMode) (Preview, []Diagnostic) {
	device := target.device
	path := resourcePath(device.ID)
	implementation, err := registry.Lookup(device.Driver)
	if err != nil {
		return Preview{}, []Diagnostic{diagnostic(CodeUnknownDriver, path+"/driver", err)}
	}
	capabilities := implementation.Capabilities()
	profile, err := selectProfile(capabilities, target.profile, mode)
	if err != nil {
		return Preview{}, []Diagnostic{diagnostic(CodeUnsupportedCapability, path+"/profile", err)}
	}
	request := driver.RenderRequest{Device: device.ID, Profile: profile, Mode: mode}
	if input != nil {
		request.Intent = input.intent
	}
	tuple := driver.CapabilityRequest{
		Platform: profile.Platform, OSRelease: profile.OSRelease, Transport: profile.Transport,
		Operation: driver.OperationRender, Mode: mode,
	}
	var failures []Diagnostic
	if input != nil {
		for _, requirement := range input.requirements {
			tuple.Feature = requirement.feature
			if err := capabilities.Require(tuple); err != nil {
				failures = append(failures, capabilityDiagnostic(requirement.path, err))
			}
		}
	}
	if len(failures) != 0 {
		return Preview{}, failures
	}
	if err := capabilities.RequireRender(request); err != nil {
		return Preview{}, []Diagnostic{capabilityDiagnostic(path, err)}
	}
	renderer, ok := implementation.(driver.Renderer)
	if !ok {
		return Preview{}, []Diagnostic{diagnostic(CodeRenderFailed, path, driver.ErrIncompleteDriver)}
	}
	preview, err := renderer.Render(ctx, request)
	if err != nil {
		if errors.Is(err, driver.ErrUnsupportedFeature) {
			return Preview{}, []Diagnostic{capabilityDiagnostic(path, err)}
		}
		code := CodeRenderFailed
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			code = CodeCanceled
		}
		return Preview{}, []Diagnostic{diagnostic(code, path, err)}
	}
	return Preview{Device: device.ID, Driver: device.Driver, Profile: profile, Text: preview.Text}, nil
}

func selectProfile(capabilities driver.Capabilities, chosen *Profile, mode intent.ManagementMode) (Profile, error) {
	if chosen != nil {
		if chosen.Transport != driver.TransportOffline {
			return Profile{}, fmt.Errorf("offline compilation requires the offline transport")
		}
		return *chosen, nil
	}
	var profile Profile
	for _, entry := range capabilities.Entries {
		if entry.Operation != driver.OperationRender || entry.Transport != driver.TransportOffline || entry.Mode != mode {
			continue
		}
		candidate := Profile{Platform: entry.Platform, OSRelease: entry.OSRelease, Transport: entry.Transport}
		if profile != (Profile{}) && profile != candidate {
			return Profile{}, fmt.Errorf("multiple offline profiles are available. Select a platform and OS release explicitly")
		}
		profile = candidate
	}
	if profile == (Profile{}) {
		return Profile{}, fmt.Errorf("no offline rendering profile is available in %s mode", mode)
	}
	return profile, nil
}
