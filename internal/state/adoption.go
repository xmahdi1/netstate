package state

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

type AdoptionPlan struct {
	SnapshotID     int64
	SnapshotDigest Digest
	Scope          []intent.ManagedResourceFields
	Digest         Digest
}

// AdoptionApproval comes from the caller's authenticated approval workflow.
// The digest binds the decision to one snapshot and exact set of fields.
type AdoptionApproval struct {
	PlanDigest Digest
	ApprovedBy string
	ApprovedAt time.Time
}

type Adoption struct {
	Plan     AdoptionPlan
	Approval AdoptionApproval
}

// ProposeAdoption prepares a local ownership change for review.
func (s *Store) ProposeAdoption(ctx context.Context, id int64, scope []intent.ManagedResourceFields, keys SnapshotKeyProvider) (AdoptionPlan, error) {
	aead, err := snapshotCipher(ctx, s.workspace, keys)
	if err != nil {
		return AdoptionPlan{}, err
	}
	snapshot, observation, err := s.readObservation(ctx, id, aead)
	if err != nil {
		return AdoptionPlan{}, err
	}
	return buildAdoptionPlan(id, snapshot, observation, scope)
}

// Adopt records approved ownership and its audit entry in one transaction.
func (s *Store) Adopt(ctx context.Context, plan AdoptionPlan, approval AdoptionApproval, keys SnapshotKeyProvider) error {
	approvedAt, err := timestamp(approval.ApprovedAt)
	if err != nil || !validApprover(approval.ApprovedBy) || approval.PlanDigest != plan.Digest {
		return ErrInvalidApproval
	}
	aead, err := snapshotCipher(ctx, s.workspace, keys)
	if err != nil {
		return err
	}
	return s.Update(ctx, func(w *Write) error {
		snapshot, observation, err := decodeObservation(w.workspace, aead, w.tx.QueryRowContext(ctx, selectObservation, plan.SnapshotID))
		if err != nil {
			return err
		}
		if snapshot.Digest != plan.SnapshotDigest || approval.ApprovedAt.Before(snapshot.CapturedAt) {
			return ErrInvalidApproval
		}
		validated, err := buildAdoptionPlan(plan.SnapshotID, snapshot, observation, plan.Scope)
		if err != nil {
			return err
		}
		if validated.Digest != plan.Digest {
			return ErrInvalidApproval
		}
		scope, err := json.Marshal(validated.Scope)
		if err != nil {
			return err
		}
		_, err = w.tx.ExecContext(ctx, "INSERT INTO adoption (digest, snapshot_id, scope, approved_by, approved_at) VALUES (?, ?, ?, ?, ?)",
			plan.Digest[:], plan.SnapshotID, string(scope), approval.ApprovedBy, approvedAt)
		if err != nil {
			return err
		}
		for _, target := range validated.Scope {
			for _, field := range target.Fields {
				if err := w.recordOwnership(Ownership{
					Device: target.Device, Resource: target.Resource, Field: field,
					ClaimedAt: approval.ApprovedAt, Adoption: plan.Digest,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Adoption loads the immutable scope and approval behind an ownership record.
func (s *Store) Adoption(ctx context.Context, digest Digest) (Adoption, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var result Adoption
	var device, captured, scope, approvedAt string
	var snapshotDigest []byte
	err := s.db.QueryRowContext(ctx, `
SELECT snapshot.id, snapshot.device, snapshot.digest, snapshot.captured_at,
       adoption.scope, adoption.approved_by, adoption.approved_at
FROM adoption JOIN snapshot ON adoption.snapshot_id = snapshot.id
WHERE adoption.digest = ?`, digest[:]).
		Scan(&result.Plan.SnapshotID, &device, &snapshotDigest, &captured, &scope, &result.Approval.ApprovedBy, &approvedAt)
	if err != nil {
		return Adoption{}, classify(err)
	}
	snapshot, err := snapshotMetadata(s.workspace, device, snapshotDigest, captured)
	if err != nil || jsonv2.Unmarshal([]byte(scope), &result.Plan.Scope) != nil ||
		result.Approval.ApprovedAt.UnmarshalText([]byte(approvedAt)) != nil || !validApprover(result.Approval.ApprovedBy) ||
		result.Approval.ApprovedAt.Before(snapshot.CapturedAt) {
		return Adoption{}, ErrCorrupt
	}
	result.Plan.SnapshotDigest = snapshot.Digest
	if expected, err := adoptionDigest(result.Plan); err != nil || expected != digest {
		return Adoption{}, ErrCorrupt
	}
	result.Plan.Digest = digest
	result.Approval.PlanDigest = digest
	return result, nil
}

func validApprover(actor string) bool {
	return actor != "" && strings.TrimSpace(actor) == actor && strings.IndexFunc(actor, unicode.IsControl) < 0
}

func buildAdoptionPlan(id int64, snapshot Snapshot, observation driver.Observation, scope []intent.ManagedResourceFields) (AdoptionPlan, error) {
	fields, err := adoptionScope(observation, scope)
	if err != nil {
		return AdoptionPlan{}, err
	}
	plan := AdoptionPlan{SnapshotID: id, SnapshotDigest: snapshot.Digest, Scope: fields}
	plan.Digest, err = adoptionDigest(plan)
	return plan, err
}

func adoptionDigest(plan AdoptionPlan) (Digest, error) {
	data, err := json.Marshal(struct {
		SnapshotID     int64
		SnapshotDigest Digest
		Scope          []intent.ManagedResourceFields
	}{plan.SnapshotID, plan.SnapshotDigest, plan.Scope})
	if err != nil {
		return Digest{}, err
	}
	return sha256.Sum256(append([]byte("netstate/adoption/v1\x00"), data...)), nil
}

func adoptionScope(observation driver.Observation, scope []intent.ManagedResourceFields) ([]intent.ManagedResourceFields, error) {
	if len(scope) == 0 {
		return nil, ErrInvalidRecord
	}
	present := make(map[observedKey]bool, len(observation.Fields))
	for _, field := range observation.Fields {
		if field.State == intent.ObservationPresent {
			present[observedKey{field.Resource, field.Field}] = true
		}
	}
	selected := make(map[intent.ResourceID][]intent.ManagedField)
	for _, target := range scope {
		if target.Device != observation.Device || len(target.Fields) == 0 {
			return nil, ErrInvalidRecord
		}
		if _, err := resourceKey(observation.Device.Workspace, target.Resource); err != nil {
			return nil, err
		}
		for _, field := range target.Fields {
			key := observedKey{target.Resource, field}
			if !present[key] {
				return nil, ErrUnobservedField
			}
			// A repeated field either lacks an observation or was already selected.
			delete(present, key)
			selected[target.Resource] = append(selected[target.Resource], field)
		}
	}
	result := make([]intent.ManagedResourceFields, 0, len(selected))
	for resource, fields := range selected {
		slices.Sort(fields)
		result = append(result, intent.ManagedResourceFields{Device: observation.Device, Resource: resource, Fields: fields})
	}
	slices.SortFunc(result, func(a, b intent.ManagedResourceFields) int {
		return cmp.Or(cmp.Compare(a.Resource.Kind, b.Resource.Kind), cmp.Compare(a.Resource.Scope, b.Resource.Scope),
			cmp.Compare(a.Resource.Name, b.Resource.Name))
	})
	return result, nil
}
