package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

type Digest [sha256.Size]byte

// Snapshot records the checksum and provenance of a separately stored object.
type Snapshot struct {
	Device     intent.ResourceID
	Digest     Digest
	CapturedAt time.Time
}

type Ownership struct {
	Device    intent.ResourceID
	Resource  intent.ResourceID
	Field     intent.ManagedField
	ClaimedAt time.Time
	Adoption  Digest // Zero for a claim that predates adoption auditing.
}

type Plan struct {
	Digest    Digest
	CreatedAt time.Time
}

// Write is valid for one Update callback.
type Write struct {
	tx        *sql.Tx
	ctx       context.Context
	workspace intent.Name
}

func (w *Write) RegisterResource(id intent.ResourceID) error {
	key, err := resourceKey(w.workspace, id)
	if err != nil {
		return err
	}
	_, err = w.tx.ExecContext(w.ctx, "INSERT INTO resource (id) VALUES (?) ON CONFLICT (id) DO NOTHING", key)
	return classify(err)
}

func (w *Write) RecordSnapshot(snapshot Snapshot) (int64, error) {
	device, err := deviceKey(w.workspace, snapshot.Device)
	if err != nil {
		return 0, err
	}
	captured, err := timestamp(snapshot.CapturedAt)
	if err != nil {
		return 0, err
	}
	result, err := w.tx.ExecContext(w.ctx,
		"INSERT INTO snapshot (device, digest, captured_at) VALUES (?, ?, ?)", device, snapshot.Digest[:], captured)
	if err != nil {
		return 0, classify(err)
	}
	return result.LastInsertId()
}

func (w *Write) recordOwnership(claim Ownership) error {
	target, err := deviceKey(w.workspace, claim.Device)
	if err != nil {
		return err
	}
	resource, err := resourceKey(w.workspace, claim.Resource)
	if err != nil {
		return err
	}
	claimed, err := timestamp(claim.ClaimedAt)
	if err != nil || claim.Field == "" {
		return ErrInvalidRecord
	}
	_, err = w.tx.ExecContext(w.ctx, "INSERT INTO ownership (device, resource, field, claimed_at, adoption_digest) VALUES (?, ?, ?, ?, ?)",
		target, resource, claim.Field, claimed, claim.Adoption[:])
	return classify(err)
}

func (w *Write) RecordPlan(plan Plan) error {
	created, err := timestamp(plan.CreatedAt)
	if err != nil {
		return err
	}
	_, err = w.tx.ExecContext(w.ctx, "INSERT INTO plan (digest, created_at) VALUES (?, ?)", plan.Digest[:], created)
	return classify(err)
}

func (s *Store) HasResource(ctx context.Context, id intent.ResourceID) (bool, error) {
	key, err := resourceKey(s.workspace, id)
	if err != nil {
		return false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var present bool
	err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resource WHERE id = ?)", key).Scan(&present)
	return present, classify(err)
}

func (s *Store) Snapshot(ctx context.Context, id int64) (Snapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var device, captured string
	var digest []byte
	err := s.db.QueryRowContext(ctx, "SELECT device, digest, captured_at FROM snapshot WHERE id = ?", id).
		Scan(&device, &digest, &captured)
	if err != nil {
		return Snapshot{}, classify(err)
	}
	return snapshotMetadata(s.workspace, device, digest, captured)
}

func snapshotMetadata(workspace intent.Name, device string, digest []byte, captured string) (Snapshot, error) {
	var metadata Snapshot
	if len(digest) != len(metadata.Digest) ||
		json.Unmarshal([]byte(device), &metadata.Device) != nil ||
		metadata.CapturedAt.UnmarshalText([]byte(captured)) != nil {
		return Snapshot{}, ErrCorrupt
	}
	if key, err := deviceKey(workspace, metadata.Device); err != nil || key != device || metadata.CapturedAt.IsZero() {
		return Snapshot{}, ErrCorrupt
	}
	copy(metadata.Digest[:], digest)
	return metadata, nil
}

func (s *Store) Ownership(ctx context.Context, device, resource intent.ResourceID, field intent.ManagedField) (Ownership, error) {
	target, err := deviceKey(s.workspace, device)
	if err != nil {
		return Ownership{}, err
	}
	key, err := resourceKey(s.workspace, resource)
	if err != nil {
		return Ownership{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var claimed string
	var adoption []byte
	err = s.db.QueryRowContext(ctx, "SELECT claimed_at, adoption_digest FROM ownership WHERE device = ? AND resource = ? AND field = ?",
		target, key, field).Scan(&claimed, &adoption)
	if err != nil {
		return Ownership{}, classify(err)
	}
	metadata := Ownership{Device: device, Resource: resource, Field: field}
	if err := metadata.ClaimedAt.UnmarshalText([]byte(claimed)); err != nil ||
		(adoption != nil && len(adoption) != len(metadata.Adoption)) {
		return Ownership{}, ErrCorrupt
	}
	copy(metadata.Adoption[:], adoption)
	return metadata, nil
}

func (s *Store) Plan(ctx context.Context, digest Digest) (Plan, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var created string
	err := s.db.QueryRowContext(ctx, "SELECT created_at FROM plan WHERE digest = ?", digest[:]).Scan(&created)
	if err != nil {
		return Plan{}, classify(err)
	}
	metadata := Plan{Digest: digest}
	if err := metadata.CreatedAt.UnmarshalText([]byte(created)); err != nil {
		return Plan{}, ErrCorrupt
	}
	return metadata, nil
}

func deviceKey(workspace intent.Name, id intent.ResourceID) (string, error) {
	if id.Kind != intent.DeviceKind {
		return "", ErrInvalidRecord
	}
	return resourceKey(workspace, id)
}

func resourceKey(workspace intent.Name, id intent.ResourceID) (string, error) {
	if id.Workspace != workspace {
		return "", ErrWorkspaceMismatch
	}
	if id.Kind == "" || id.Kind == intent.WorkspaceKind || !id.Name.Valid() || (id.Scope != "" && !id.Scope.Valid()) {
		return "", ErrInvalidRecord
	}
	value, err := json.Marshal(id)
	return string(value), err
}

func timestamp(t time.Time) (string, error) {
	if t.IsZero() {
		return "", ErrInvalidRecord
	}
	encoded, err := t.UTC().MarshalText()
	return string(encoded), err
}
