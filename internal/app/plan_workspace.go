package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

var (
	ErrMissingObservation = errors.New("saved observation is missing")
	ErrStaleObservation   = errors.New("saved observation is stale")
)

type PlanningRequest struct {
	Manifest    string
	StateDir    string
	KeyFile     string
	SnapshotIDs []int64
	MaxAge      time.Duration
}

type DriftView struct {
	APIVersion  string               `json:"apiVersion"`
	Workspace   intent.Name          `json:"workspace"`
	SnapshotIDs []int64              `json:"snapshotIds"`
	Fields      []planner.DriftField `json:"fields"`
}

type planningState struct {
	store        *state.Store
	key          [32]byte
	registry     driver.Registry
	desired      intent.CanonicalWorkspace
	observations map[intent.ResourceID][]planner.PlanSnapshot
	fields       []planner.Field
	expires      time.Time
}

func (p *planningState) close() {
	clear(p.key[:])
	_ = p.store.Close()
}

func (p *planningState) snapshotKey(context.Context, intent.Name) ([32]byte, error) {
	return p.key, nil
}

func (s Service) PreviewPlan(ctx context.Context, request PlanningRequest, path string, now time.Time) (PlanView, error) {
	loaded, err := loadPlanningState(ctx, request, now)
	if err != nil {
		return PlanView{}, err
	}
	defer loaded.close()
	artifact, err := loaded.previewArtifact(ctx, request, now)
	if err != nil {
		return PlanView{}, err
	}
	return savePlanView(ctx, artifact, path)
}

// PreviewPlan builds a preview against this loaded revision and saved observations.
func (p PreparedWorkspace) PreviewPlan(ctx context.Context, request PlanningRequest, now time.Time) (PlanView, error) {
	if len(request.SnapshotIDs) == 0 || request.MaxAge <= 0 || now.IsZero() {
		return PlanView{}, ErrMissingObservation
	}
	loaded, err := openPlanningWorkspace(ctx, request, now, state.OpenReadOnly, p.registry, p.workspace.Desired)
	if err != nil {
		return PlanView{}, err
	}
	defer loaded.close()
	artifact, err := loaded.previewArtifact(ctx, request, now)
	if err != nil {
		return PlanView{}, err
	}
	return savePlanView(ctx, artifact, "")
}

func (loaded *planningState) previewArtifact(ctx context.Context, request PlanningRequest, now time.Time) (planner.PlanArtifact, error) {
	diffRequest := planner.DiffRequest{Desired: loaded.desired, SnapshotIDs: request.SnapshotIDs}
	var diff planner.DiffResult
	var err error
	if loaded.desired.Management.Mode == intent.ModeAuthoritative {
		diff, err = planner.DiffAuthoritative(ctx, loaded.registry, loaded.store, loaded.snapshotKey, diffRequest)
	} else {
		diff, err = planner.DiffScoped(ctx, loaded.store, loaded.snapshotKey, diffRequest)
	}
	if err != nil {
		return planner.PlanArtifact{}, err
	}
	// Saved field observations do not prove that a topology change preserves
	// management reachability. Keep such proposals blocked.
	schedule, err := planner.ScheduleChanges(planner.ScheduleRequest{Diff: diff})
	if err != nil {
		return planner.PlanArtifact{}, err
	}
	inputs, err := loaded.planInputs(ctx)
	if err != nil {
		return planner.PlanArtifact{}, err
	}
	var proposals []planner.Change
	if len(schedule.Blockers) != 0 {
		proposals = diff.Changes
	}
	key := loaded.planKey()
	defer clear(key[:])
	return planner.NewPlanArtifact(key, planner.PlanRequest{
		Inputs: inputs, CreatedAt: now, ExpiresAt: loaded.expires, Schedule: schedule, Proposals: proposals,
	})
}

func (p *planningState) planKey() planner.PlanKey {
	mac := hmac.New(sha256.New, p.key[:])
	_, _ = mac.Write([]byte("netstate/plan-commitment/v1"))
	var key planner.PlanKey
	mac.Sum(key[:0])
	return key
}

func savePlanView(ctx context.Context, artifact planner.PlanArtifact, path string) (PlanView, error) {
	review, err := artifact.Review()
	if err != nil {
		return PlanView{}, err
	}
	view := PlanView{APIVersion: planViewVersion, ID: artifact.ID(), Plan: review}
	if path != "" {
		data, err := json.Marshal(artifact)
		if err != nil {
			return PlanView{}, err
		}
		files, err := publishFiles(ctx, filepath.Dir(path), []newFile{{name: filepath.Base(path), contents: append(data, '\n')}})
		if err != nil {
			return PlanView{}, err
		}
		view.SavedPath = files[0]
	}
	return view, nil
}

func (s Service) Drift(ctx context.Context, request PlanningRequest, now time.Time) (DriftView, error) {
	loaded, err := loadPlanningState(ctx, request, now)
	if err != nil {
		return DriftView{}, err
	}
	defer loaded.close()
	fields, err := planner.ClassifyDrift(ctx, loaded.store, loaded.snapshotKey,
		planner.DiffRequest{Desired: loaded.desired, SnapshotIDs: request.SnapshotIDs}, loaded.fields)
	if err != nil {
		return DriftView{}, err
	}
	ids := slices.Clone(request.SnapshotIDs)
	slices.Sort(ids)
	return DriftView{APIVersion: "netstate.io/drift/v1alpha1", Workspace: loaded.desired.ID.Name,
		SnapshotIDs: ids, Fields: fields}, nil
}

func loadPlanningState(ctx context.Context, request PlanningRequest, now time.Time) (*planningState, error) {
	return openPlanningState(ctx, request, now, state.OpenReadOnly)
}

func openPlanningState(ctx context.Context, request PlanningRequest, now time.Time,
	open func(context.Context, string, intent.Name) (*state.Store, error)) (*planningState, error) {
	if len(request.SnapshotIDs) == 0 || request.MaxAge <= 0 || now.IsZero() {
		return nil, ErrMissingObservation
	}
	registry, err := builtInDrivers()
	if err != nil {
		return nil, err
	}
	desired, err := intent.LoadCanonicalWorkspace(request.Manifest, registry.ExtensionSchemas()...)
	if err != nil {
		return nil, err
	}
	return openPlanningWorkspace(ctx, request, now, open, registry, desired)
}

func openPlanningWorkspace(ctx context.Context, request PlanningRequest, now time.Time,
	open func(context.Context, string, intent.Name) (*state.Store, error),
	registry driver.Registry, desired intent.CanonicalWorkspace) (*planningState, error) {
	store, err := open(ctx, request.StateDir, desired.ID.Name)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, state.ErrNotFound) {
		return nil, fmt.Errorf("%w: run discover or select its state directory", ErrMissingObservation)
	}
	if err != nil {
		return nil, err
	}

	loaded := &planningState{
		store: store, registry: registry, desired: desired, expires: now.Add(request.MaxAge),
		observations: make(map[intent.ResourceID][]planner.PlanSnapshot),
	}
	if err := loaded.readSnapshots(ctx, request, now); err != nil {
		loaded.close()
		return nil, err
	}
	return loaded, nil
}

func (p *planningState) readSnapshots(ctx context.Context, request PlanningRequest, now time.Time) error {
	key, err := state.FileSnapshotKeys(request.KeyFile)(ctx, p.desired.ID.Name)
	if err != nil || key == ([32]byte{}) {
		return state.ErrSnapshotKey
	}
	p.key = key
	clear(key[:])
	devices := make(map[intent.ResourceID]intent.DriverRef, len(p.desired.Devices))
	fingerprints := make(map[intent.ResourceID]string, len(p.desired.Devices))
	for _, device := range p.desired.Devices {
		devices[device.ID] = device.Driver
	}
	seen := make(map[int64]bool, len(request.SnapshotIDs))
	for _, id := range request.SnapshotIDs {
		if id <= 0 || seen[id] {
			return fmt.Errorf("%w: select distinct positive snapshot IDs", ErrMissingObservation)
		}
		seen[id] = true
		snapshot, err := p.store.Snapshot(ctx, id)
		if errors.Is(err, state.ErrNotFound) {
			return fmt.Errorf("%w: snapshot %d. Run discover again or select an existing ID", ErrMissingObservation, id)
		}
		if err != nil {
			return err
		}
		ends := snapshot.CapturedAt.Add(request.MaxAge)
		if snapshot.CapturedAt.After(now) || !now.Before(ends) {
			return fmt.Errorf("%w: snapshot %d is outside the observation age limit. Run discover again", ErrStaleObservation, id)
		}
		if ends.Before(p.expires) {
			p.expires = ends
		}
		observation, err := p.store.Observation(ctx, id, p.snapshotKey)
		if errors.Is(err, state.ErrNotFound) {
			return fmt.Errorf("%w: snapshot %d has no observation data. Run discover again", ErrMissingObservation, id)
		}
		if err != nil {
			return err
		}
		implementation, err := p.registry.Lookup(devices[snapshot.Device])
		if err != nil || observation.Capability.Mode != p.desired.Management.Mode ||
			implementation.Capabilities().Require(observation.Capability) != nil {
			return fmt.Errorf("%w: snapshot %d no longer matches an enrolled driver profile", ErrStaleObservation, id)
		}
		if prior := fingerprints[snapshot.Device]; prior != "" && prior != observation.Fingerprint {
			return fmt.Errorf("%w: snapshots for device %q have different identities. Run discovery again", ErrStaleObservation, snapshot.Device.Name)
		}
		fingerprints[snapshot.Device] = observation.Fingerprint
		p.observations[snapshot.Device] = append(p.observations[snapshot.Device], planner.SnapshotBinding(id, snapshot))
		for _, field := range observation.Fields {
			p.fields = append(p.fields, planner.Field{Device: observation.Device, Resource: field.Resource, Name: field.Field})
		}
	}
	for _, scope := range planningScope(p.desired.Management) {
		if len(p.observations[scope.Device]) == 0 {
			return fmt.Errorf("%w: device %q has no selected observation. Run discover for that target", ErrMissingObservation, scope.Device.Name)
		}
	}
	return nil
}

func (p *planningState) planInputs(ctx context.Context) (planner.PlanInputs, error) {
	engine, err := engineDigest()
	if err != nil {
		return planner.PlanInputs{}, err
	}
	policy, err := p.policyDigest(ctx)
	if err != nil {
		return planner.PlanInputs{}, err
	}
	targets := make([]planner.PlanTarget, 0, len(p.observations))
	for _, device := range p.desired.Devices {
		snapshots := p.observations[device.ID]
		if len(snapshots) == 0 {
			continue
		}
		implementation, err := p.registry.Lookup(device.Driver)
		if err != nil {
			return planner.PlanInputs{}, err
		}
		capabilities, err := json.Marshal(implementation.Capabilities())
		if err != nil {
			return planner.PlanInputs{}, err
		}
		driverIdentity := sha256.New()
		_, _ = driverIdentity.Write(engine[:])
		_, _ = io.WriteString(driverIdentity, string(device.Driver))
		var driverDigest planner.PlanDigest
		driverIdentity.Sum(driverDigest[:0])
		targets = append(targets, planner.PlanTarget{
			Device: device.ID, Driver: device.Driver, DriverDigest: driverDigest,
			CapabilityDigest: planner.PlanDigest(sha256.Sum256(capabilities)), Snapshots: snapshots,
		})
	}
	return planner.PlanInputs{Desired: p.desired, EngineDigest: engine, PolicyDigest: policy, Targets: targets}, nil
}

func (p *planningState) policyDigest(ctx context.Context) (planner.PlanDigest, error) {
	hash := sha256.New()
	_, _ = io.WriteString(hash, "netstate/planning-policy/v1\x00")
	encoder := json.NewEncoder(hash)
	for _, scope := range planningScope(p.desired.Management) {
		for _, field := range scope.Fields {
			claim, err := p.store.Ownership(ctx, scope.Device, scope.Resource, field)
			if err != nil && !errors.Is(err, state.ErrNotFound) {
				return planner.PlanDigest{}, err
			}
			if err := encoder.Encode(claim); err != nil {
				return planner.PlanDigest{}, err
			}
		}
	}
	var digest planner.PlanDigest
	hash.Sum(digest[:0])
	return digest, nil
}

func planningScope(management intent.CanonicalManagement) []intent.ManagedResourceFields {
	if management.Mode == intent.ModeAuthoritative {
		return management.Boundaries
	}
	return management.Ownership
}

func engineDigest() (planner.PlanDigest, error) {
	path, err := os.Executable()
	if err != nil {
		return planner.PlanDigest{}, err
	}
	file, err := os.Open(path)
	if err != nil {
		return planner.PlanDigest{}, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return planner.PlanDigest{}, err
	}
	var digest planner.PlanDigest
	hash.Sum(digest[:0])
	return digest, nil
}
