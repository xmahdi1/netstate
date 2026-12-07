package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestHistoryListsAndInspectsWithoutChangingState(t *testing.T) {
	const workspace = "history-lab"
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state")
	store, err := state.Open(ctx, path, workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	plan := sha256.Sum256([]byte("fixture plan"))
	newPlan := sha256.Sum256([]byte("second fixture plan"))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.Update(ctx, func(w *state.Write) error {
		if err := w.RecordPlan(state.Plan{Digest: plan, CreatedAt: time.Now()}); err != nil {
			return err
		}
		return w.RecordPlan(state.Plan{Digest: newPlan, CreatedAt: time.Now()})
	}))
	older, err := store.BeginExecution(ctx, plan)
	must(err)
	must(older.Finish(ctx))
	device := intent.ResourceID{Workspace: workspace, ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}}
	port := intent.ResourceID{Workspace: workspace, ResourceRef: intent.ResourceRef{Kind: intent.InterfaceKind, Name: "uplink"}}
	op := state.OperationIntent{Device: device, Resource: port, Digest: sha256.Sum256([]byte("fixture change"))}
	interrupted, err := store.BeginExecution(ctx, plan)
	must(err)
	must(interrupted.Prepare(ctx, []state.OperationIntent{op}))
	must(interrupted.StartOperation(ctx, 0, op.Digest))
	must(interrupted.Interrupt(ctx))
	journal, err := store.ExecutionJournal(ctx, interrupted.ID())
	must(err)
	// The history command sees the journal reference without the snapshot key.
	keys := func(context.Context, intent.Name) ([32]byte, error) {
		return sha256.Sum256([]byte("fixture observation key")), nil
	}
	snapshot, err := store.SaveDiscoveredObservation(ctx, driver.Observation{
		Device: device, Fingerprint: "private-fingerprint", ObservedAt: time.Now().UTC(), Complete: true,
		Capability: driver.CapabilityRequest{Platform: "fixture", OSRelease: "fixture", Transport: "fixture",
			Operation: driver.OperationDiscover, Feature: driver.FeatureInterface, Mode: intent.ModeScoped},
		Fields: []driver.ObservedField{{Resource: port, Field: "mtu", State: intent.ObservationPresent, Value: json.RawMessage(`1450`)}},
	}, keys)
	must(err)
	must(store.ResolveInterrupted(ctx, interrupted.ID(), journal.InterruptedAt,
		[]state.OperationReadback{{Position: 0, Snapshot: snapshot, Outcome: state.OperationApplied}}))
	latest, err := store.BeginExecution(ctx, newPlan)
	must(err)
	must(latest.Prepare(ctx, []state.OperationIntent{op}))
	must(latest.StartOperation(ctx, 0, op.Digest))
	must(store.Close())

	base := []string{"history", "--workspace", workspace, "--state-dir", path}
	call := func(want int, arguments ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(ctx, app.New(version), append(slices.Clone(base), arguments...), &stdout, &stderr)
		if code != want || (want == exitSuccess && stderr.Len() != 0) || (want != exitSuccess && stdout.Len() != 0) {
			t.Fatalf("history %v returned %d, want %d\nstdout: %s\nstderr: %s", arguments, code, want, &stdout, &stderr)
		}
		return stdout.String()
	}
	read := func(arguments ...string) app.HistoryView {
		t.Helper()
		output := call(exitSuccess, append([]string{"--format", "json"}, arguments...)...)
		if strings.Contains(output, "private-fingerprint") || strings.Contains(output, `"value"`) {
			t.Fatalf("history included snapshot payload: %s", output)
		}
		var view app.HistoryView
		must(json.Unmarshal([]byte(output), &view))
		return view
	}
	page := read("--limit", "2")
	if page.APIVersion != "netstate.io/history/v1alpha1" || page.NextBefore != interrupted.ID() || len(page.Runs) != 2 ||
		page.Runs[0].ID != latest.ID() || page.Runs[0].State != "unfinished" || page.Runs[1].ID != interrupted.ID() ||
		len(page.Runs[0].Operations) != 0 {
		t.Fatalf("unexpected first page: %+v", page)
	}
	next := read("--limit", "2", "--before", "2")
	if next.NextBefore != 0 || len(next.Runs) != 1 || next.Runs[0].ID != older.ID() {
		t.Fatalf("unexpected second page: %+v", next)
	}
	details := read("--run", "2")
	if len(details.Runs) != 1 || details.Runs[0].InterruptedAt.IsZero() || len(details.Runs[0].Operations) != 1 {
		t.Fatalf("interruption is missing from details: %+v", details)
	}
	entry := details.Runs[0].Operations[0]
	if entry.Status != state.OperationUnknown || entry.Readback != state.OperationApplied || entry.ReadbackSnapshot != snapshot {
		t.Fatalf("original outcome or readback missing: %+v", entry)
	}
	human := call(exitSuccess, "--run", "2")
	if !strings.Contains(human, "finished after interruption") || !strings.Contains(human, "Interface/uplink  unknown") ||
		!strings.Contains(human, "Readback applied (snapshot 1)") {
		t.Fatalf("unexpected history output: %s", human)
	}
	unfinished := read("--run", "3")
	if len(unfinished.Runs) != 1 || len(unfinished.Runs[0].Operations) != 1 || !unfinished.Runs[0].InterruptedAt.IsZero() ||
		unfinished.Runs[0].Operations[0].Status != state.OperationStarted {
		t.Fatalf("read-only history changed unfinished run: %+v", unfinished)
	}
	call(exitConflict, "--run", "99")
	call(exitUsage, "--run", "0")
	call(exitUsage, "--run", "1", "--before", "2")
	call(exitUsage, "--limit", "101")
}

func TestHistoryDoesNotCreateWorkspaceState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), app.New(version), []string{"history", "--workspace", "lab", "--state-dir", path}, &stdout, &stderr)
	if code != exitConflict || stdout.Len() != 0 {
		t.Fatalf("missing state returned %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("history created the missing directory: %v", err)
	}
}
