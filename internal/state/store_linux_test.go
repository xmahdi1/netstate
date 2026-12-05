package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

const workspace = intent.Name("lab")

func resource(kind intent.Kind, name intent.Name) intent.ResourceID {
	return intent.ResourceID{Workspace: workspace, ResourceRef: intent.ResourceRef{Kind: kind, Name: name}}
}

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(t.Context(), path, workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func privateTestDirectory(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRecordsSurviveReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := openTestStore(t, dir)
	device := resource(intent.DeviceKind, "edge")
	port := resource(intent.InterfaceKind, "uplink")
	secondPort := port
	secondPort.Scope = "floor-two"
	recorded := time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)
	snapshot := Snapshot{Device: device, Digest: sha256.Sum256([]byte("fixture snapshot")), CapturedAt: recorded}
	ownership := Ownership{Device: device, Resource: port, Field: "mtu", ClaimedAt: recorded}
	plan := Plan{Digest: sha256.Sum256([]byte("fixture plan")), CreatedAt: recorded}

	var snapshotID int64
	err := store.Update(t.Context(), func(write *Write) error {
		for _, id := range []intent.ResourceID{device, port, secondPort, port} {
			if err := write.RegisterResource(id); err != nil {
				return err
			}
		}
		var err error
		snapshotID, err = write.RecordSnapshot(snapshot)
		if err != nil {
			return err
		}
		if err := write.RecordOwnership(ownership); err != nil {
			return err
		}
		return write.RecordPlan(plan)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(t.Context(), dir, "other"); !errors.Is(err, ErrWorkspaceMismatch) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("different workspace opened state: %v", err)
	}
	store = openTestStore(t, dir)
	for _, id := range []intent.ResourceID{device, port, secondPort} {
		if present, err := store.HasResource(t.Context(), id); !present || err != nil {
			t.Errorf("resource %v missing: %v", id, err)
		}
	}
	if got, err := store.Snapshot(t.Context(), snapshotID); got != snapshot || err != nil {
		t.Errorf("snapshot = %+v, %v", got, err)
	}
	if got, err := store.Ownership(t.Context(), device, port, ownership.Field); got != ownership || err != nil {
		t.Errorf("ownership = %+v, %v", got, err)
	}
	if _, err := store.Ownership(t.Context(), device, secondPort, ownership.Field); !errors.Is(err, ErrNotFound) {
		t.Errorf("unexpected ownership for the other port: %v", err)
	}
	if got, err := store.Plan(t.Context(), plan.Digest); got != plan || err != nil {
		t.Errorf("plan = %+v, %v", got, err)
	}
	if err := store.Update(t.Context(), func(write *Write) error {
		return write.RecordOwnership(ownership)
	}); !errors.Is(err, ErrConflict) {
		t.Errorf("overlapping ownership = %v, want conflict", err)
	}
}

func TestUpdateRollsBackOnFailure(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "state"))
	device := resource(intent.DeviceKind, "edge")
	foreignDevice := device
	foreignDevice.Workspace = "other"
	err := store.Update(t.Context(), func(write *Write) error {
		if err := write.RegisterResource(device); err != nil {
			return err
		}
		return write.RegisterResource(foreignDevice)
	})
	if !errors.Is(err, ErrWorkspaceMismatch) {
		t.Fatalf("got %v, want workspace mismatch", err)
	}
	if present, err := store.HasResource(t.Context(), device); present || err != nil {
		t.Fatalf("aborted update left device in state, query error %v", err)
	}
	err = store.Update(t.Context(), func(write *Write) error {
		_, err := write.RecordSnapshot(Snapshot{Device: device, CapturedAt: time.Now()})
		return err
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("snapshot with no registered device = %v, want missing reference", err)
	}
}

func TestWriterLockAcrossProcesses(t *testing.T) {
	dir := privateTestDirectory(t)
	store := openTestStore(t, dir)
	if second, err := Open(t.Context(), dir, workspace); !errors.Is(err, ErrBusy) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("second writer got %v, want busy", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestWriterLockChild$")
	cmd.Env = append(os.Environ(), "NETSTATE_TEST_LOCK_DIR="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("writer child: %v\n%s", err, output)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	openTestStore(t, dir)
}

func TestSQLiteWriteContention(t *testing.T) {
	dir := privateTestDirectory(t)
	store := openTestStore(t, dir)
	other := rawDatabase(t, dir)
	tx, err := other.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := store.Update(t.Context(), func(*Write) error {
		t.Error("ran update while a SQLite write transaction was active")
		return nil
	}); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want busy", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(t.Context(), func(write *Write) error {
		return write.RegisterResource(resource(intent.DeviceKind, "edge"))
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWriterLockChild(t *testing.T) {
	dir := os.Getenv("NETSTATE_TEST_LOCK_DIR")
	if dir == "" {
		t.Skip("run by writer lock test")
	}
	store, err := Open(t.Context(), dir, workspace)
	if store != nil {
		store.Close()
	}
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want busy", err)
	}
}

func TestStatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state #1?mode=ro")
	store := openTestStore(t, path)
	assertMode(t, path, 0700)
	assertMode(t, filepath.Join(path, databaseName), 0600)
	if err := store.Update(t.Context(), func(write *Write) error {
		if err := write.RegisterResource(resource(intent.DeviceKind, "edge")); err != nil {
			return err
		}
		assertMode(t, filepath.Join(path, databaseName+"-journal"), 0600)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s mode = %04o, want %04o", filepath.Base(path), info.Mode().Perm(), want)
	}
}

func TestUnsafeFilesAreRejected(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, dir, outside string) error
	}{
		{"directory permissions", func(_ *testing.T, dir, _ string) error { return os.Chmod(dir, 0755) }},
		{"database permissions", func(_ *testing.T, dir, _ string) error {
			return os.WriteFile(filepath.Join(dir, databaseName), []byte("fixture"), 0644)
		}},
		{"database symlink", func(_ *testing.T, dir, outside string) error {
			return os.Symlink(outside, filepath.Join(dir, databaseName))
		}},
		{"database hard link", func(_ *testing.T, dir, outside string) error {
			return os.Link(outside, filepath.Join(dir, databaseName))
		}},
		{"journal symlink", func(t *testing.T, dir, outside string) error {
			if err := openTestStore(t, dir).Close(); err != nil {
				return err
			}
			return os.Symlink(outside, filepath.Join(dir, databaseName+"-journal"))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := privateTestDirectory(t)
			outside := filepath.Join(t.TempDir(), "outside.db")
			if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := test.setup(t, dir, outside); err != nil {
				t.Fatal(err)
			}
			assertOpenError(t, dir, ErrUnsafeLocation)
			data, err := os.ReadFile(outside)
			if err != nil || string(data) != "unchanged" {
				t.Fatalf("outside file changed: %q, %v", data, err)
			}
		})
	}
	dir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	assertOpenError(t, dir, ErrUnsafeLocation)
}

func assertOpenError(t *testing.T, path string, want error) {
	t.Helper()
	store, err := Open(t.Context(), path, workspace)
	if store != nil {
		store.Close()
	}
	if !errors.Is(err, want) {
		t.Fatalf("open got %v, want %v", err, want)
	}
}

func rawDatabase(t *testing.T, dir string) *sql.DB {
	t.Helper()
	file := filepath.Join(dir, databaseName)
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(file, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := connect(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
