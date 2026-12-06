package preflight

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/planner"
)

type baselineRead struct {
	request     driver.ObservationRequest
	fingerprint string
	values      map[planner.Field]json.RawMessage
}

func (g *Gate) checkEvidence(ctx context.Context, started time.Time, review planner.PlanReview, request Request, steps []Step) error {
	if request.Store == nil || request.SnapshotKeys == nil {
		return ErrObservation
	}
	needed := make(map[planner.Field]bool, len(review.Changes))
	for _, change := range review.Changes {
		needed[change.Field] = true
	}
	// A bounded authoritative plan depends on every field in its boundary.
	if review.Binding.Mode == intent.ModeAuthoritative {
		for _, scope := range request.Current.Desired.Management.Boundaries {
			for _, name := range scope.Fields {
				needed[planner.Field{Device: scope.Device, Resource: scope.Resource, Name: name}] = true
			}
		}
	}

	var reads []baselineRead
	fingerprints := make(map[intent.ResourceID]string)
	baseline := make(map[planner.Field]json.RawMessage, len(needed))
	profiles := make(map[planner.Field]driver.CapabilityRequest, len(needed))
	for _, target := range review.Binding.Targets {
		implementation, err := g.registry.Lookup(target.Driver)
		if err != nil {
			return ErrCapability
		}
		capabilities := implementation.Capabilities()
		for _, expected := range target.Snapshots {
			snapshot, err := request.Store.Snapshot(ctx, expected.ID)
			if err != nil || snapshot.Device != target.Device || expected.Device != target.Device ||
				planner.PlanDigest(snapshot.Digest) != expected.Digest || !snapshot.CapturedAt.Equal(expected.CapturedAt) {
				return checkError(ctx, ErrObservation)
			}
			observation, err := request.Store.Observation(ctx, expected.ID, request.SnapshotKeys)
			if err != nil || observation.Device != target.Device || observation.Fingerprint == "" ||
				!observation.ObservedAt.Equal(expected.CapturedAt) {
				return checkError(ctx, ErrObservation)
			}
			if previous := fingerprints[target.Device]; previous != "" && previous != observation.Fingerprint {
				return ErrIdentity
			}
			fingerprints[target.Device] = observation.Fingerprint
			if observation.Capability.Operation != driver.OperationDiscover || observation.Capability.Mode != review.Binding.Mode ||
				capabilities.Require(observation.Capability) != nil {
				return ErrCapability
			}

			read := baselineRead{fingerprint: observation.Fingerprint, values: make(map[planner.Field]json.RawMessage)}
			read.request.Target = driver.Target{Device: target.Device, Capability: observation.Capability}
			scopeIndex := make(map[intent.ResourceID]int)
			for _, observed := range observation.Fields {
				field := planner.Field{Device: target.Device, Resource: observed.Resource, Name: observed.Field}
				if !needed[field] {
					continue
				}
				value, known := planner.KnownValue(field, observed)
				if _, duplicate := baseline[field]; !known || duplicate || observation.Capability.Feature != field.Feature() {
					return ErrObservation
				}
				baseline[field], profiles[field], read.values[field] = value, observation.Capability, value
				i, found := scopeIndex[field.Resource]
				if !found {
					i = len(read.request.Scope)
					scopeIndex[field.Resource] = i
					read.request.Scope = append(read.request.Scope, intent.ManagedResourceFields{Device: field.Device, Resource: field.Resource})
				}
				read.request.Scope[i].Fields = append(read.request.Scope[i].Fields, field.Name)
			}
			if len(read.values) != 0 {
				reads = append(reads, read)
			}
		}
	}
	if len(baseline) != len(needed) {
		return ErrObservation
	}
	if err := planner.CheckReviewedChanges(request.Key, review.Changes, baseline, request.Current.Desired); err != nil {
		return err
	}
	for _, change := range review.Changes {
		profile := profiles[change.Field]
		if profile.Platform != change.Apply.Platform || profile.OSRelease != change.Apply.OSRelease {
			return ErrCapability
		}
	}
	for _, read := range reads {
		if err := g.checkFreshRead(ctx, started, read); err != nil {
			return err
		}
	}
	for _, change := range review.Changes {
		if err := ctx.Err(); err != nil {
			return err
		}
		proof := WriteCheck{Target: driver.Target{Device: change.Device, Capability: *change.Apply},
			Field: change.Field, Fingerprint: fingerprints[change.Device], Risk: change.Risk}
		evidence, err := g.verifier.CheckWrite(ctx, proof)
		if err != nil || evidence.Target != proof.Target || evidence.Fingerprint != proof.Fingerprint {
			return checkError(ctx, ErrIdentity)
		}
		if evidence.ManagementImpact != planner.ManagementPathUnaffected ||
			(change.NeedsReferenceCheck() && !evidence.ReferencesChecked) ||
			(change.Risk == planner.RiskHigh && !evidence.RecoveryReady) {
			return ErrUnsafe
		}
	}
	for i := range steps {
		steps[i].Fingerprint = fingerprints[steps[i].Field.Device]
		steps[i].Baseline = bytes.Clone(baseline[steps[i].Field])
		steps[i].readCapability = profiles[steps[i].Field]
	}
	return nil
}

func recoveryReadbacks(changes []planner.PlanChange, steps []Step) []baselineRead {
	accepted := make(map[planner.Field]Step, len(changes))
	for _, step := range steps {
		accepted[step.Field] = step
	}
	reads := make([]baselineRead, 0, len(changes))
	for _, change := range changes {
		step := accepted[change.Field]
		reads = append(reads, baselineRead{
			fingerprint: step.Fingerprint, values: map[planner.Field]json.RawMessage{change.Field: bytes.Clone(change.After)},
			request: driver.ObservationRequest{
				Target: driver.Target{Device: change.Device, Capability: step.readCapability},
				Scope: []intent.ManagedResourceFields{{Device: change.Device, Resource: change.Resource,
					Fields: []intent.ManagedField{change.Name}}},
			},
		})
	}
	return reads
}

// VerifyRecovery checks fresh independent readback against every field in
// the approved recovery artifact. The caller still holds its write lock.
func (g *Gate) VerifyRecovery(ctx context.Context, prepared Prepared) error {
	if prepared.approval.gate != g || prepared.approval.recovery.Run == 0 || len(prepared.restored) == 0 {
		return ErrApproval
	}
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	started := g.now()
	for _, read := range prepared.restored {
		if err := g.checkFreshRead(ctx, started, read); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (g *Gate) checkFreshRead(ctx context.Context, started time.Time, read baselineRead) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fresh, err := g.verifier.Discover(ctx, read.request)
	if err != nil {
		return checkError(ctx, ErrObservation)
	}
	if fresh.Device != read.request.Target.Device || fresh.Fingerprint != read.fingerprint {
		return ErrIdentity
	}
	if fresh.Capability != read.request.Target.Capability || !fresh.Complete || len(fresh.Fields) != len(read.values) ||
		fresh.ObservedAt.Before(started) || fresh.ObservedAt.After(g.now()) {
		return ErrObservation
	}
	seen := make(map[planner.Field]bool, len(fresh.Fields))
	for _, observed := range fresh.Fields {
		field := planner.Field{Device: fresh.Device, Resource: observed.Resource, Name: observed.Field}
		expected, found := read.values[field]
		value, known := planner.KnownValue(field, observed)
		if !found || !known || seen[field] || !bytes.Equal(value, expected) {
			return ErrObservation
		}
		seen[field] = true
	}
	return nil
}

func checkError(ctx context.Context, fallback error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}
