package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestShowSnapshotFromExistingState(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "store")
	keyFile := filepath.Join(root, "snapshot.key")
	key := sha256.Sum256([]byte("fixture snapshot key"))
	if err := os.WriteFile(keyFile, key[:], 0600); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(t.Context(), directory, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	device := testReviewDevice()
	port := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "uplink"}}
	if err := store.Update(t.Context(), func(write *state.Write) error { return write.RegisterResource(device) }); err != nil {
		t.Fatal(err)
	}
	id, err := store.SaveObservation(t.Context(), driver.Observation{
		Device: device, Fingerprint: "fixture-peer", ObservedAt: time.Now().UTC(),
		Capability: driver.CapabilityRequest{Platform: "fixture", OSRelease: "fixture-v1", Transport: "fixture-read",
			Feature: driver.FeatureInterface, Operation: driver.OperationDiscover, Mode: intent.ModeScoped},
		Fields: []driver.ObservedField{
			{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: json.RawMessage("1500")},
			{Resource: port, Field: "description", State: intent.ObservationPresent, Value: json.RawMessage(`"sensitive fixture"`)},
			{Resource: port, Field: "ipv4", State: intent.ObservationUnknown},
		},
	}, func(context.Context, intent.Name) ([32]byte, error) { return key, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(directory, "state.db")
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"show", "--snapshot", strconv.FormatInt(id, 10), "--state-dir", directory, "--workspace", "lab", "--key-file", keyFile}
	for _, format := range []string{"human", "json"} {
		var stdout, stderr bytes.Buffer
		if status := run(t.Context(), app.New(version), append(args, "--format", format), &stdout, &stderr); status != 0 {
			t.Fatalf("inspection failed: %s", &stderr)
		}
		if strings.Contains(stdout.String(), "sensitive fixture") {
			t.Fatalf("unredacted output: %s", &stdout)
		}
		if format == "json" {
			var view app.SnapshotView
			if err := json.Unmarshal(stdout.Bytes(), &view); err != nil || len(view.Fields) != 3 ||
				view.Complete || view.Fields[0].State != "present" || !view.Fields[0].Redacted ||
				view.Fields[1].State != "unknown" || string(view.Fields[2].Value) != "1500" {
				t.Fatalf("snapshot: %+v, %v", view, err)
			}
		} else if !strings.Contains(stdout.String(), "uplink.mtu present 1500") ||
			!strings.Contains(stdout.String(), "uplink.ipv4 unknown") {
			t.Fatalf("unexpected output: %s", &stdout)
		}
	}
	after, err := os.ReadFile(db)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("inspection altered state: %v", err)
	}

	if err := os.Chmod(keyFile, 0644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), args, &stdout, &stderr); status != 1 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "Use the private key file") {
		t.Fatalf("non-private key file = %d, %s, %s", status, &stdout, &stderr)
	}
}

func TestShowMissingStateDoesNotCreateDirectory(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "missing")
	args := []string{"show", "--snapshot", "1", "--state-dir", directory, "--workspace", "lab", "--key-file", "snapshot.key"}
	var stdout, stderr bytes.Buffer
	if status := run(t.Context(), app.New(version), args, &stdout, &stderr); status != 1 ||
		!strings.Contains(stderr.String(), "workspace state is missing") {
		t.Fatalf("missing state = %d, %s, %s", status, &stdout, &stderr)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("inspection created state: %v", err)
	}
}
