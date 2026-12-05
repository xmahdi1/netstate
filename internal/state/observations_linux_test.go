package state

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func fixtureKey(context.Context, intent.Name) ([32]byte, error) {
	return sha256.Sum256([]byte("fixture snapshot key")), nil
}

func observedFixture() driver.Observation {
	port := resource(intent.InterfaceKind, "uplink")
	return driver.Observation{
		Device: resource(intent.DeviceKind, "edge"), Fingerprint: "fixture-peer-fingerprint",
		ObservedAt: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC),
		Capability: driver.CapabilityRequest{
			Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-read",
			Feature: driver.FeatureInterface, Operation: driver.OperationDiscover, Mode: intent.ModeScoped,
		},
		Fields: []driver.ObservedField{
			{Resource: port, Field: "adminState", State: intent.ObservationPresent, Value: json.RawMessage(`"up"`)},
			{Resource: port, Field: "description", State: intent.ObservationUnknown},
			{Resource: port, Field: "ipv4", State: intent.ObservationAbsent},
			{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: json.RawMessage(`1400`)},
		},
	}
}

func saveFixture(t *testing.T, store *Store, fixture driver.Observation) int64 {
	t.Helper()
	if err := store.Update(t.Context(), func(w *Write) error { return w.RegisterResource(fixture.Device) }); err != nil {
		t.Fatal(err)
	}
	id, err := store.SaveObservation(t.Context(), fixture, fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestObservationSnapshotPersistsWithoutOwnership(t *testing.T) {
	dir := privateTestDirectory(t)
	store := openTestStore(t, dir)
	fixture := observedFixture()
	if _, err := store.SaveObservation(t.Context(), fixture, fixtureKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unregistered device saved an observation: %v", err)
	}
	id := saveFixture(t, store, fixture)
	observation, err := store.Observation(t.Context(), id, fixtureKey)
	if err != nil || !reflect.DeepEqual(observation, fixture) {
		t.Fatalf("snapshot = %+v, %v", observation, err)
	}
	var count int
	if err := store.db.QueryRow("SELECT count(*) FROM snapshot").Scan(&count); err != nil || count != 1 {
		t.Fatalf("snapshot count = %d, %v", count, err)
	}
	port := fixture.Fields[0].Resource
	if present, err := store.HasResource(t.Context(), port); err != nil || !present {
		t.Fatalf("imported resource = %t, %v", present, err)
	}
	if _, err := store.Ownership(t.Context(), fixture.Device, port, "mtu"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("saved observation claimed ownership: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, databaseName))
	if err != nil || bytes.Contains(raw, []byte(fixture.Fingerprint)) {
		t.Fatalf("snapshot provenance was stored in plaintext or state failed to read: %v", err)
	}
	store = openTestStore(t, dir)
	if got, err := store.Observation(t.Context(), id, fixtureKey); err != nil || !reflect.DeepEqual(got, fixture) {
		t.Fatalf("reopened snapshot = %+v, %v", got, err)
	}
}

func TestObservationRejectsWrongKeyAndDamagedPayload(t *testing.T) {
	store := openTestStore(t, privateTestDirectory(t))
	id := saveFixture(t, store, observedFixture())
	if _, err := store.Observation(t.Context(), id, nil); !errors.Is(err, ErrSnapshotKey) {
		t.Fatalf("missing key got %v", err)
	}
	wrong := func(context.Context, intent.Name) ([32]byte, error) {
		return sha256.Sum256([]byte("wrong fixture key")), nil
	}
	if _, err := store.Observation(t.Context(), id, wrong); !errors.Is(err, ErrSnapshotKey) {
		t.Fatalf("wrong key got %v", err)
	}
	if rejected, err := store.SaveObservation(t.Context(), observedFixture(), wrong); rejected != 0 || !errors.Is(err, ErrSnapshotKey) {
		t.Fatalf("wrong write key produced snapshot %d, error %v", rejected, err)
	}
	other := observedFixture()
	other.Device.Name = "other"
	if rejected, err := store.SaveDiscoveredObservation(t.Context(), other, wrong); rejected != 0 || !errors.Is(err, ErrSnapshotKey) {
		t.Fatalf("wrong discovery key produced snapshot %d, error %v", rejected, err)
	}
	if found, err := store.HasResource(t.Context(), other.Device); err != nil || found {
		t.Fatalf("failed discovery registered its device: %t, %v", found, err)
	}
	var count int
	if err := store.db.QueryRow("SELECT count(*) FROM snapshot").Scan(&count); err != nil || count != 1 {
		t.Fatalf("snapshot count = %d, %v", count, err)
	}
	execFixture(t, store.db, "UPDATE observation_payload SET ciphertext = zeroblob(length(ciphertext)) WHERE snapshot_id = ?", id)
	if _, err := store.Observation(t.Context(), id, fixtureKey); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("damaged payload got %v", err)
	}
}

func TestObservationWriteFailureRollsBackResourceAndSnapshot(t *testing.T) {
	store := openTestStore(t, privateTestDirectory(t))
	fixture := observedFixture()
	if err := store.Update(t.Context(), func(w *Write) error { return w.RegisterResource(fixture.Device) }); err != nil {
		t.Fatal(err)
	}
	execFixture(t, store.db, `CREATE TRIGGER reject_snapshot BEFORE INSERT ON observation_payload
BEGIN SELECT RAISE(ABORT, 'fixture write failure'); END`)
	if id, err := store.SaveObservation(t.Context(), fixture, fixtureKey); id != 0 || err == nil {
		t.Fatalf("failed payload produced snapshot id %d, error %v", id, err)
	}
	var count int
	if err := store.db.QueryRow("SELECT count(*) FROM snapshot").Scan(&count); err != nil || count != 0 {
		t.Fatalf("snapshot count = %d, %v", count, err)
	}
	if present, err := store.HasResource(t.Context(), fixture.Fields[0].Resource); err != nil || present {
		t.Fatalf("failed snapshot left resource metadata: %t, %v", present, err)
	}
}

func TestObservationRejectsInconsistentFields(t *testing.T) {
	store := openTestStore(t, privateTestDirectory(t))
	for _, change := range []func(*driver.Observation){
		func(o *driver.Observation) { o.Complete = true },
		func(o *driver.Observation) { o.Fields = append(o.Fields, o.Fields[0]) },
		func(o *driver.Observation) { o.Fields[1].Value = json.RawMessage(`"unexpected"`) },
		func(o *driver.Observation) { o.Fields[0].Value = json.RawMessage(`{"a":1,"a":2}`) },
		func(o *driver.Observation) { o.Fields[0].Resource.Scope = "other" },
	} {
		fixture := observedFixture()
		change(&fixture)
		if id, err := store.SaveObservation(t.Context(), fixture, fixtureKey); id != 0 || !errors.Is(err, ErrInvalidRecord) {
			t.Errorf("bad snapshot produced id %d, error %v", id, err)
		}
	}
}
