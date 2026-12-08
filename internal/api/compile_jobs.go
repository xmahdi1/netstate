package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/http"

	"github.com/xmahdi1/netstate/internal/compiler"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/drivers/linuxfrr"
	"github.com/xmahdi1/netstate/internal/drivers/srlinux"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

const maxJobTargets = 32

type compileRequest struct {
	Revision string          `json:"revision"`
	Targets  json.RawMessage `json:"targets"`
}

type compileTargetRequest struct {
	Name  intent.Name     `json:"name"`
	Scope json.RawMessage `json:"scope"`
}

type compileJobPayload struct {
	IntentDigest [32]byte    `json:"intentDigest"`
	Targets      []DeviceRef `json:"targets"`
}

func (routes *jobRoutes) compile(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	var request compileRequest
	digest, ok := decodeJobRequest(w, r, &request)
	if !ok {
		return
	}
	targets, valid := compileTargets(request.Targets)
	if !valid {
		writeProblem(w, CorrelationID(r.Context()), http.StatusBadRequest, "invalid_request")
		return
	}
	routes.submit(w, r, workspace, state.JobCompilation, "", request.Revision, digest, func() (any, error) {
		return compileJobPayload{IntentDigest: workspace.digest, Targets: targets}, nil
	})
}

func compileTargets(raw json.RawMessage) ([]DeviceRef, bool) {
	if raw == nil {
		return nil, true
	}
	var requests []compileTargetRequest
	if err := jsonv2.Unmarshal(raw, &requests, jsonv2.RejectUnknownMembers(true)); err != nil ||
		len(requests) < 1 || len(requests) > maxJobTargets {
		return nil, false
	}
	targets := make([]DeviceRef, 0, len(requests))
	seen := make(map[DeviceRef]bool, len(requests))
	for _, request := range requests {
		target := DeviceRef{Name: request.Name}
		if request.Scope != nil && (json.Unmarshal(request.Scope, &target.Scope) != nil || !target.Scope.Valid()) {
			return nil, false
		}
		if !target.Name.Valid() || seen[target] {
			return nil, false
		}
		seen[target] = true
		targets = append(targets, target)
	}
	return targets, true
}

type nativePreviewView struct {
	Device  intent.ResourceID `json:"device"`
	Driver  intent.DriverRef  `json:"driver"`
	Profile driver.Profile    `json:"profile"`
	Text    string            `json:"text"`
}

type compileOutputView struct {
	Previews    []nativePreviewView `json:"previews"`
	Provisional bool                `json:"provisional"`
	Applicable  bool                `json:"applicable"`
}

type compileReportView struct {
	APIVersion  string                `json:"apiVersion"`
	Diagnostics []compiler.Diagnostic `json:"diagnostics"`
	Output      *compileOutputView    `json:"output,omitempty"`
}

func compileJob(ctx context.Context, work state.JobWork, workspace workspaceView) (state.JobOutcome, error) {
	var payload compileJobPayload
	if err := json.Unmarshal(work.Payload, &payload); err != nil {
		return state.JobOutcome{}, err
	}
	if work.Revision != workspace.metadata.Revision || payload.IntentDigest != workspace.digest {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "revision_conflict"}, nil
	}
	if len(payload.Targets) == 0 && len(workspace.devices) > maxJobTargets {
		return state.JobOutcome{State: state.JobFailed, ProblemCode: "invalid_intent"}, nil
	}
	options := compiler.Options{Targets: make([]compiler.Target, 0, len(payload.Targets))}
	for _, target := range payload.Targets {
		options.Targets = append(options.Targets, compiler.Target{Device: intent.NamedReference{Name: target.Name, Scope: target.Scope}})
	}
	compiled := workspace.prepared.Compile(ctx, options)
	if err := ctx.Err(); err != nil {
		return state.JobOutcome{}, err
	}
	report := compileReportView{APIVersion: compiled.APIVersion, Diagnostics: safeValidationDiagnostics(compiled.Diagnostics)}
	outcome := state.JobOutcome{State: state.JobFailed, ProblemCode: "invalid_intent"}
	if compiled.Output != nil {
		previews := make([]nativePreviewView, 0, len(compiled.Output.Previews))
		for _, preview := range compiled.Output.Previews {
			// These renderers only emit supported network fields. Future drivers
			// need review before their native text can be returned by the API.
			var text string
			switch preview.Driver {
			case linuxfrr.ID, srlinux.ID, (driver.Mock{}).ID():
				text = preview.Text
			}
			previews = append(previews, nativePreviewView{
				Device: preview.Device, Driver: preview.Driver, Profile: preview.Profile, Text: text,
			})
		}
		report.Output = &compileOutputView{Previews: previews, Provisional: true, Applicable: false}
		outcome = state.JobOutcome{State: state.JobSucceeded}
	}
	output, err := json.Marshal(report)
	if err != nil {
		return state.JobOutcome{}, err
	}
	outcome.Output = string(output)
	return outcome, nil
}
