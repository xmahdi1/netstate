package state

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

const (
	observationVersion = 1
	maxObservationSize = 16 << 20
)

// SnapshotKeyProvider supplies a dedicated AES-256 key for a workspace.
// The provider keeps the key outside the workspace state directory.
type SnapshotKeyProvider func(context.Context, intent.Name) ([32]byte, error)

type observedKey struct {
	resource intent.ResourceID
	field    intent.ManagedField
}

// SaveObservation persists a normalized discovery result for a registered
// device. Saving an observation registers its resource IDs without creating
// ownership records.
func (s *Store) SaveObservation(ctx context.Context, observation driver.Observation, keys SnapshotKeyProvider) (int64, error) {
	return s.saveObservation(ctx, observation, keys, false)
}

// SaveDiscoveredObservation registers an authorized device and saves its first
// or subsequent observation in one transaction.
func (s *Store) SaveDiscoveredObservation(ctx context.Context, observation driver.Observation, keys SnapshotKeyProvider) (int64, error) {
	return s.saveObservation(ctx, observation, keys, true)
}

func (s *Store) saveObservation(ctx context.Context, observation driver.Observation, keys SnapshotKeyProvider, registerDevice bool) (int64, error) {
	if err := validateObservation(s.workspace, observation); err != nil {
		return 0, err
	}
	device, _ := deviceKey(s.workspace, observation.Device)
	captured, _ := timestamp(observation.ObservedAt)
	plain, err := json.Marshal(observation)
	if err != nil || len(plain) > maxObservationSize {
		return 0, ErrInvalidRecord
	}
	defer clear(plain)
	aead, err := snapshotCipher(ctx, s.workspace, keys)
	if err != nil {
		return 0, err
	}
	ciphertext := aead.Seal(nil, nil, plain, observationAssociatedData(device, captured))
	snapshot := Snapshot{Device: observation.Device, CapturedAt: observation.ObservedAt, Digest: sha256.Sum256(ciphertext)}

	var id int64
	if err := s.Update(ctx, func(w *Write) error {
		// One workspace uses one key. Check it before adding another payload.
		_, _, err := decodeObservation(w.workspace, aead, w.tx.QueryRowContext(ctx, latestObservation))
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if registerDevice {
			if err := w.RegisterResource(observation.Device); err != nil {
				return err
			}
		}
		id, err = w.RecordSnapshot(snapshot)
		if err != nil {
			return err
		}
		registered := make(map[intent.ResourceID]bool)
		for _, field := range observation.Fields {
			if registered[field.Resource] {
				continue
			}
			if err := w.RegisterResource(field.Resource); err != nil {
				return err
			}
			registered[field.Resource] = true
		}
		_, err = w.tx.ExecContext(w.ctx, "INSERT INTO observation_payload (snapshot_id, version, ciphertext) VALUES (?, ?, ?)",
			id, observationVersion, ciphertext)
		return err
	}); err != nil {
		return 0, err
	}
	return id, nil
}

// Observation loads the immutable normalized result, including unknown and
// absent fields. Metadata-only snapshots from schema 2 have no result to load.
func (s *Store) Observation(ctx context.Context, id int64, keys SnapshotKeyProvider) (driver.Observation, error) {
	aead, err := snapshotCipher(ctx, s.workspace, keys)
	if err != nil {
		return driver.Observation{}, err
	}
	_, observation, err := s.readObservation(ctx, id, aead)
	return observation, err
}

func snapshotCipher(ctx context.Context, workspace intent.Name, keys SnapshotKeyProvider) (cipher.AEAD, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if keys == nil {
		return nil, ErrSnapshotKey
	}
	key, err := keys(ctx, workspace)
	defer clear(key[:])
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || key == ([32]byte{}) {
		return nil, ErrSnapshotKey
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, ErrSnapshotKey
	}
	return cipher.NewGCMWithRandomNonce(block)
}

const observationRows = `
SELECT snapshot.device, snapshot.digest, snapshot.captured_at,
       observation_payload.version, observation_payload.ciphertext
FROM snapshot JOIN observation_payload ON snapshot.id = observation_payload.snapshot_id`

const selectObservation = observationRows + ` WHERE snapshot.id = ?`
const latestObservation = observationRows + ` ORDER BY observation_payload.snapshot_id DESC LIMIT 1`

func (s *Store) readObservation(ctx context.Context, id int64, aead cipher.AEAD) (Snapshot, driver.Observation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return decodeObservation(s.workspace, aead, s.db.QueryRowContext(ctx, selectObservation, id))
}

func decodeObservation(workspace intent.Name, aead cipher.AEAD, row *sql.Row) (Snapshot, driver.Observation, error) {
	var device, captured string
	var digest, ciphertext []byte
	var version int
	if err := row.Scan(&device, &digest, &captured, &version, &ciphertext); err != nil {
		return Snapshot{}, driver.Observation{}, classify(err)
	}
	snapshot, err := snapshotMetadata(workspace, device, digest, captured)
	if err != nil || version != observationVersion || len(ciphertext) < aead.Overhead() ||
		len(ciphertext) > maxObservationSize+aead.Overhead() || sha256.Sum256(ciphertext) != snapshot.Digest {
		return Snapshot{}, driver.Observation{}, ErrCorrupt
	}
	plain, err := aead.Open(nil, nil, ciphertext, observationAssociatedData(device, captured))
	if err != nil {
		return Snapshot{}, driver.Observation{}, ErrSnapshotKey
	}
	defer clear(plain)
	var observation driver.Observation
	if err := jsonv2.Unmarshal(plain, &observation); err != nil || observation.Device != snapshot.Device ||
		!observation.ObservedAt.Equal(snapshot.CapturedAt) {
		return Snapshot{}, driver.Observation{}, ErrCorrupt
	}
	for i := range observation.Fields {
		field := &observation.Fields[i]
		// JSON represents a nil RawMessage as null. A present null remains
		// meaningful, for example for the default routing context.
		if field.State != intent.ObservationPresent && string(field.Value) == "null" {
			field.Value = nil
		}
	}
	if err := validateObservation(workspace, observation); err != nil {
		return Snapshot{}, driver.Observation{}, ErrCorrupt
	}
	return snapshot, observation, nil
}

func observationAssociatedData(device, captured string) []byte {
	return []byte("netstate/observation/v1\x00" + device + "\x00" + captured)
}

func validateObservation(workspace intent.Name, observation driver.Observation) error {
	if _, err := deviceKey(workspace, observation.Device); err != nil {
		return err
	}
	if _, err := timestamp(observation.ObservedAt); err != nil {
		return err
	}
	capability := observation.Capability
	if strings.TrimSpace(observation.Fingerprint) == "" || len(observation.Fields) == 0 ||
		capability.Operation != driver.OperationDiscover || capability.Platform == "" || capability.OSRelease == "" ||
		capability.Feature == "" || capability.Transport == "" || capability.Transport == driver.TransportOffline ||
		(capability.Mode != intent.ModeScoped && capability.Mode != intent.ModeAuthoritative) {
		return ErrInvalidRecord
	}
	complete := true
	seen := make(map[observedKey]bool, len(observation.Fields))
	for _, field := range observation.Fields {
		if _, err := resourceKey(workspace, field.Resource); err != nil {
			return err
		}
		key := observedKey{field.Resource, field.Field}
		if seen[key] || strings.TrimSpace(string(field.Field)) == "" ||
			field.Resource.Kind == intent.InterfaceKind && field.Resource.Scope != observation.Device.Scope {
			return ErrInvalidRecord
		}
		seen[key] = true
		switch field.State {
		case intent.ObservationPresent:
			if !intent.SupportsManagedField(field.Resource.Kind, field.Field) || !jsontext.Value(field.Value).IsValid() {
				return ErrInvalidRecord
			}
		case intent.ObservationUnknown, intent.ObservationAbsent:
			if len(field.Value) != 0 {
				return ErrInvalidRecord
			}
			complete = complete && field.State == intent.ObservationAbsent
		default:
			return ErrInvalidRecord
		}
	}
	if observation.Complete != complete {
		return ErrInvalidRecord
	}
	return nil
}
