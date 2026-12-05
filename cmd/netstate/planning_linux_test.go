package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/xmahdi1/netstate/internal/planner"
	"github.com/xmahdi1/netstate/internal/state"
)

func planningFixture(t *testing.T, captured time.Time) []string {
	t.Helper()
	root := t.TempDir()
	directory := filepath.Join(root, "store")
	manifest := filepath.Join(root, "netstate.yaml")
	keyFile := filepath.Join(root, "snapshot.key")
	key := sha256.Sum256([]byte("planner CLI fixture key"))
	for path, content := range map[string][]byte{
		keyFile: key[:],
		manifest: []byte(`apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: lab}
spec:
  sources: [network.yaml]
  management:
    ownership:
      - device: {name: edge}
        resource: {kind: Interface, name: uplink}
        fields: [ipv4]
`),
		filepath.Join(root, "network.yaml"): []byte(`apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge}
spec:
  driver: linux.frr
  interfaces: {uplink: eth0}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: routed}
spec:
  targets:
    - device: {name: edge}
      interface: uplink
      ipv4: {addresses: [203.0.113.1/30]}
`),
	} {
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := state.Open(t.Context(), directory, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	port := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "uplink"}}
	id, err := store.SaveDiscoveredObservation(t.Context(), driver.Observation{
		Device: testReviewDevice(), Fingerprint: "fixture-peer", ObservedAt: captured,
		Capability: driver.CapabilityRequest{
			Platform: "linux-netns", OSRelease: "7.0.0-42-generic+iproute2-6.19.0",
			Transport: "local-iproute2", Feature: driver.FeatureInterface, Operation: driver.OperationDiscover, Mode: intent.ModeScoped,
		},
		Fields: []driver.ObservedField{
			{Resource: port, Field: "ipv4", State: intent.ObservationAbsent},
			{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: json.RawMessage("1500")},
			{Resource: port, Field: "adminState", State: intent.ObservationUnknown},
		},
	}, func(context.Context, intent.Name) ([32]byte, error) { return key, nil })
	if err != nil {
		t.Fatal(err)
	}
	return []string{"-f", manifest, "--state-dir", directory, "--key-file", keyFile, "--snapshot", strconv.FormatInt(id, 10)}
}

func TestPlanSavesBlockedPreviewAndShowVerifiesIt(t *testing.T) {
	options := planningFixture(t, time.Now().Add(-time.Minute))
	path := filepath.Join(t.TempDir(), "plan.json")
	var stdout, stderr bytes.Buffer
	args := append(append([]string{"plan"}, options...), "--out", path, "--format", "json")
	if status := run(t.Context(), app.New(version), args, &stdout, &stderr); status != exitConflict || stderr.Len() != 0 {
		t.Fatalf("plan = %d, %s, %s", status, &stdout, &stderr)
	}
	var view app.PlanView
	if err := json.Unmarshal(stdout.Bytes(), &view); err != nil || view.SavedPath != path || len(view.Plan.Changes) != 0 ||
		len(view.Plan.Proposals) != 1 || view.Plan.Proposals[0].Kind != driver.ChangeCreate ||
		len(view.Plan.Blockers) != 1 || view.Plan.Blockers[0].Code != planner.UnverifiedManagement {
		t.Fatalf("plan = %+v, %v", view, err)
	}
	stdout.Reset()
	stderr.Reset()
	show := []string{"show", "--id", hex.EncodeToString(view.ID[:]), path}
	if status := run(t.Context(), app.New(version), show, &stdout, &stderr); status != exitSuccess ||
		!strings.Contains(stdout.String(), "Proposed create edge Interface/uplink.ipv4") ||
		!strings.Contains(stdout.String(), "management_path_unknown") {
		t.Fatalf("show = %d, %s, %s", status, &stdout, &stderr)
	}
}

func TestDriftFormatsAndSnapshotErrors(t *testing.T) {
	t.Run("fresh", func(t *testing.T) {
		options := planningFixture(t, time.Now().Add(-time.Minute))
		for _, format := range []string{"human", "json"} {
			var stdout, stderr bytes.Buffer
			args := append(append([]string{"drift"}, options...), "--format", format)
			if status := run(t.Context(), app.New(version), args, &stdout, &stderr); status != exitSuccess {
				t.Fatalf("drift = %d, %s, %s", status, &stdout, &stderr)
			}
			if format == "json" {
				var view app.DriftView
				if err := json.Unmarshal(stdout.Bytes(), &view); err != nil || len(view.Fields) != 3 ||
					view.Fields[0].Class != planner.DriftUnknown || view.Fields[1].Class != planner.DriftUnmanaged ||
					view.Fields[1].ObservedState != "absent" || string(view.Fields[2].Observed) != "1500" {
					t.Fatalf("drift = %+v, %v", view, err)
				}
			} else if !strings.Contains(stdout.String(), "Interface/uplink.adminState unknown") ||
				!strings.Contains(stdout.String(), "Interface/uplink.mtu unmanaged") {
				t.Fatalf("drift = %s", &stdout)
			}
		}

		options[len(options)-1] = "999"
		var stdout, stderr bytes.Buffer
		if status := run(t.Context(), app.New(version), append([]string{"drift"}, options...), &stdout, &stderr); status != exitConflict ||
			!strings.Contains(stderr.String(), "Run discover again or select an existing ID") {
			t.Fatalf("missing snapshot = %d, %s, %s", status, &stdout, &stderr)
		}
	})
	t.Run("stale", func(t *testing.T) {
		options := planningFixture(t, time.Now().Add(-time.Hour))
		var stdout, stderr bytes.Buffer
		if status := run(t.Context(), app.New(version), append([]string{"plan"}, options...), &stdout, &stderr); status != exitConflict ||
			!strings.Contains(stderr.String(), "outside the observation age limit") {
			t.Fatalf("stale snapshot = %d, %s, %s", status, &stdout, &stderr)
		}
	})
}
