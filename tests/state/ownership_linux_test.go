package state_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
	"github.com/xmahdi1/netstate/internal/state"
)

func TestWorkspaceWriterOwnership(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "workspace")
	local, err := state.Open(t.Context(), dir, "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	if unexpected, err := state.ReserveWorkspace(t.Context(), dir); !errors.Is(err, state.ErrBusy) {
		if unexpected != nil {
			_ = unexpected.Close()
		}
		t.Fatalf("reservation with an active local writer returned %v", err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	owner, err := state.ReserveWorkspace(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	if unexpected, err := state.ReserveWorkspace(t.Context(), dir); !errors.Is(err, state.ErrBusy) {
		if unexpected != nil {
			_ = unexpected.Close()
		}
		t.Fatalf("second server reservation returned %v", err)
	}
	ctx := owner.Context(t.Context())
	first, err := state.OpenExisting(ctx, dir, "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	resource := intent.ResourceID{Workspace: "lab", ResourceRef: intent.ResourceRef{Kind: intent.DeviceKind, Name: "edge"}}
	if err := first.Update(ctx, func(w *state.Write) error { return w.RegisterResource(resource) }); err != nil {
		t.Fatal(err)
	}
	if unexpected, err := state.OpenExisting(ctx, dir, "lab"); !errors.Is(err, state.ErrBusy) {
		if unexpected != nil {
			_ = unexpected.Close()
		}
		t.Fatalf("server bypassed the per-operation lock: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	assertLocalWriterBlocked(t, dir)
	readOnly, err := state.OpenReadOnly(t.Context(), dir, "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readOnly.Close() })
	if present, err := readOnly.HasResource(t.Context(), resource); err != nil || !present {
		t.Fatalf("local inspection could not read committed state: %v", err)
	}
	if err := readOnly.Close(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if unexpected, err := state.OpenExisting(ctx, dir, "lab"); !errors.Is(err, state.ErrBusy) {
		if unexpected != nil {
			_ = unexpected.Close()
		}
		t.Fatalf("released reservation still authorized a write: %v", err)
	}
	local, err = state.OpenExisting(t.Context(), dir, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
}

func assertLocalWriterBlocked(t *testing.T, dir string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	child := exec.CommandContext(ctx, executable, "-test.run=^TestIndependentWorkspaceWriterChild$")
	child.Env = append(os.Environ(), "NETSTATE_TEST_RESERVED_WORKSPACE="+dir)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("independent local process: %v\n%s", err, output)
	}
}

func TestIndependentWorkspaceWriterChild(t *testing.T) {
	dir := os.Getenv("NETSTATE_TEST_RESERVED_WORKSPACE")
	if dir == "" {
		t.Skip("run by the workspace writer ownership test")
	}
	store, err := state.OpenExisting(t.Context(), dir, "lab")
	if store != nil {
		_ = store.Close()
	}
	if !errors.Is(err, state.ErrBusy) {
		t.Fatalf("local writer opened a reserved workspace: %v", err)
	}
}

func TestWorkspaceReservationRejectsLinkedLockFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "workspace")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".writer.lock")
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := state.ReserveWorkspace(t.Context(), dir); !errors.Is(err, state.ErrUnsafeLocation) {
		t.Fatalf("symlinked lock was accepted: %v", err)
	}
}

func TestOneServerContextCanOwnMultipleWorkspaces(t *testing.T) {
	root := t.TempDir()
	ctx := t.Context()
	for _, name := range []intent.Name{"first", "second"} {
		dir := filepath.Join(root, string(name))
		store, err := state.Open(t.Context(), dir, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		owner, err := state.ReserveWorkspace(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = owner.Close() })
		ctx = owner.Context(ctx)
	}
	for _, name := range []intent.Name{"first", "second"} {
		store, err := state.OpenExisting(ctx, filepath.Join(root, string(name)), name)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
