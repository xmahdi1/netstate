package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

const planViewVersion = "netstate.io/plan-view/v1alpha1"
const snapshotViewVersion = "netstate.io/snapshot-view/v1alpha1"

type PlanView struct {
	APIVersion string             `json:"apiVersion"`
	ID         planner.PlanDigest `json:"id"`
	Expired    bool               `json:"expired"`
	SavedPath  string             `json:"savedPath,omitempty"`
	Plan       planner.PlanReview `json:"plan"`
}

type SnapshotView struct {
	APIVersion string                        `json:"apiVersion"`
	ID         int64                         `json:"id"`
	Device     intent.ResourceID             `json:"device"`
	CapturedAt time.Time                     `json:"capturedAt"`
	Complete   bool                          `json:"complete"`
	Fields     []planner.ObservedFieldReview `json:"fields"`
}

func (s Service) ShowPlan(ctx context.Context, path string, id planner.PlanDigest, now time.Time) (PlanView, error) {
	artifact, err := readPlanFile(ctx, path, id)
	if err != nil {
		return PlanView{}, err
	}
	review, err := artifact.Review()
	if err != nil {
		return PlanView{}, err
	}
	return PlanView{APIVersion: planViewVersion, ID: id, Expired: !now.Before(review.ExpiresAt), Plan: review}, nil
}

func readPlanFile(ctx context.Context, path string, id planner.PlanDigest) (planner.PlanArtifact, error) {
	if err := ctx.Err(); err != nil {
		return planner.PlanArtifact{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return planner.PlanArtifact{}, err
	}
	if !info.Mode().IsRegular() {
		return planner.PlanArtifact{}, errors.New("select a regular plan file")
	}
	file, err := os.Open(path)
	if err != nil {
		return planner.PlanArtifact{}, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return planner.PlanArtifact{}, errors.New("plan file changed before it could be read")
	}
	return planner.ReadPlanArtifact(file, id)
}

func (s Service) ShowSnapshot(ctx context.Context, directory string, workspace intent.Name, id int64, keys state.SnapshotKeyProvider) (SnapshotView, error) {
	store, err := state.OpenReadOnly(ctx, directory, workspace)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, state.ErrNotFound) {
		return SnapshotView{}, errors.New("workspace state is missing. Select the state directory from discovery")
	}
	if err != nil {
		return SnapshotView{}, err
	}
	defer store.Close()

	observation, err := store.Observation(ctx, id, keys)
	if errors.Is(err, state.ErrNotFound) {
		return SnapshotView{}, fmt.Errorf("snapshot %d is missing. Select a saved observation ID or run discovery again", id)
	}
	if errors.Is(err, state.ErrSnapshotKey) {
		return SnapshotView{}, errors.New("cannot decrypt the snapshot. Use the private key file from this workspace")
	}
	if err != nil {
		return SnapshotView{}, err
	}
	return snapshotView(id, observation), nil
}

func snapshotView(id int64, observation driver.Observation) SnapshotView {
	fields := planner.ReviewObservationFields(observation)
	complete := observation.Complete && !slices.ContainsFunc(fields, func(field planner.ObservedFieldReview) bool {
		return field.State == "unknown"
	})
	return SnapshotView{APIVersion: snapshotViewVersion, ID: id, Device: observation.Device,
		CapturedAt: observation.ObservedAt, Complete: complete, Fields: fields}
}
