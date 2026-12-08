package state_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestSensitiveSnapshotFieldsAreEncrypted(t *testing.T) {
	const description = `"fixture-private-interface-description"`
	const fingerprint = "fixture-private-device-fingerprint"
	const workspace intent.Name = "snapshot-fixture"
	directory := filepath.Join(t.TempDir(), "state")
	store, err := state.Open(t.Context(), directory, workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var key [32]byte
	rand.Read(key[:])
	defer clear(key[:])
	keys := func(context.Context, intent.Name) ([32]byte, error) { return key, nil }
	device := intent.ResourceID{Workspace: workspace, ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}}
	port := intent.ResourceID{Workspace: workspace, ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "uplink"}}
	id, err := store.SaveDiscoveredObservation(t.Context(), driver.Observation{
		Device: device, Fingerprint: fingerprint, ObservedAt: time.Now().UTC(), Complete: true,
		Capability: driver.CapabilityRequest{
			Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-read",
			Feature: driver.FeatureInterface, Operation: driver.OperationDiscover, Mode: intent.ModeScoped,
		},
		Fields: []driver.ObservedField{
			{Resource: port, Field: "description", State: intent.ObservationPresent, Value: json.RawMessage(description)},
		},
	}, keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(directory, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(description)) || bytes.Contains(stored, []byte(fingerprint)) ||
		bytes.Contains(stored, key[:]) {
		t.Fatal("snapshot state contained plaintext sensitive data")
	}
	snapshot, err := state.OpenReadOnly(t.Context(), directory, workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	if _, err := snapshot.Observation(t.Context(), id, nil); !errors.Is(err, state.ErrSnapshotKey) {
		t.Fatalf("snapshot did not require a key: %v", err)
	}
	observation, err := snapshot.Observation(t.Context(), id, keys)
	if err != nil || observation.Fingerprint != fingerprint || len(observation.Fields) != 1 ||
		string(observation.Fields[0].Value) != description {
		t.Fatal("decrypting the snapshot did not restore its observation")
	}
}
