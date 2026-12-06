package state

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xmahdi1/netstate/internal/intent"
)

func TestMigrationPreservesLegacySnapshotAndOwnership(t *testing.T) {
	dir := privateTestDirectory(t)
	device := resource(intent.DeviceKind, "existing")
	port := resource(intent.InterfaceKind, "uplink")
	prepareVersionOne(t, dir, device)
	db := rawDatabase(t, dir)
	execFixture(t, db, metadataSchema)
	execFixture(t, db, "PRAGMA user_version = 2")
	deviceID, _ := deviceKey(workspace, device)
	portID, _ := resourceKey(workspace, port)
	recorded := time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)
	digest := sha256.Sum256([]byte("legacy metadata"))
	execFixture(t, db, "INSERT INTO resource (id) VALUES (?)", portID)
	execFixture(t, db, "INSERT INTO snapshot (id, device, digest, captured_at) VALUES (7, ?, ?, ?)",
		deviceID, digest[:], recorded.Format(time.RFC3339))
	execFixture(t, db, "INSERT INTO ownership (device, resource, field, claimed_at) VALUES (?, ?, 'mtu', ?)",
		deviceID, portID, recorded.Format(time.RFC3339))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t, dir)
	if got, err := store.Snapshot(t.Context(), 7); err != nil || got != (Snapshot{Device: device, Digest: digest, CapturedAt: recorded}) {
		t.Fatalf("snapshot = %+v, %v", got, err)
	}
	if got, err := store.Ownership(t.Context(), device, port, "mtu"); err != nil ||
		got != (Ownership{Device: device, Resource: port, Field: "mtu", ClaimedAt: recorded}) {
		t.Fatalf("legacy ownership = %+v, %v", got, err)
	}
	if _, err := store.Observation(t.Context(), 7, fixtureKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("metadata-only snapshot returned a payload: %v", err)
	}
}

func TestJournalMigrationPreservesVersionThreePlan(t *testing.T) {
	dir := privateTestDirectory(t)
	prepareVersionOne(t, dir, resource(intent.DeviceKind, "existing"))
	db := rawDatabase(t, dir)
	execFixture(t, db, metadataSchema)
	execFixture(t, db, observationSchema)
	execFixture(t, db, "PRAGMA user_version = 3")
	digest := sha256.Sum256([]byte("existing plan"))
	created := time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)
	execFixture(t, db, "INSERT INTO plan (digest, created_at) VALUES (?, ?)", digest[:], created.Format(time.RFC3339))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t, dir)
	got, err := store.Plan(t.Context(), digest)
	if err != nil || got != (Plan{Digest: digest, CreatedAt: created}) {
		t.Fatalf("plan after migration: %+v, %v", got, err)
	}
	run, err := store.BeginExecution(t.Context(), digest)
	wantJournalError(t, err, nil)
	wantJournalError(t, run.Finish(t.Context()), nil)
}

func TestMigrationPreservesExistingIDs(t *testing.T) {
	dir := privateTestDirectory(t)
	device := resource(intent.DeviceKind, "existing")
	prepareVersionOne(t, dir, device)
	store := openTestStore(t, dir)
	if present, err := store.HasResource(t.Context(), device); !present || err != nil {
		t.Fatalf("migration lost an existing ID: %v", err)
	}
	var version int
	if err := store.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("schema version is %d, query error %v", version, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	openTestStore(t, dir)
}

func TestRecoveryMigrationPreservesVersionFourJournal(t *testing.T) {
	dir := privateTestDirectory(t)
	device := resource(intent.DeviceKind, "existing")
	prepareVersionOne(t, dir, device)
	db := rawDatabase(t, dir)
	execFixture(t, db, metadataSchema)
	execFixture(t, db, observationSchema)
	execFixture(t, db, journalSchema)
	execFixture(t, db, "PRAGMA user_version = 4")
	digest := sha256.Sum256([]byte("previous plan"))
	op := sha256.Sum256([]byte("previous operation"))
	created := time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC).Format(time.RFC3339)
	target, err := deviceKey(workspace, device)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, db, "INSERT INTO plan (digest, created_at) VALUES (?, ?)", digest[:], created)
	execFixture(t, db, "INSERT INTO execution_run (id, plan_digest, created_at, prepared, finished_at) VALUES (9, ?, ?, 1, ?)",
		digest[:], created, created)
	execFixture(t, db, `INSERT INTO execution_operation
		(run_id, position, device, resource, intent_digest, status, started_at, result_at)
		VALUES (9, 0, ?, ?, ?, 'applied', ?, ?)`, target, target, op[:], created, created)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t, dir)
	journal, err := store.ExecutionJournal(t.Context(), 9)
	if err != nil || journal.Plan != digest || journal.Recovery != "" || journal.RecoveryOf != 0 ||
		len(journal.Operations) != 1 || journal.Operations[0].Digest != op || journal.Operations[0].Status != OperationApplied {
		t.Fatalf("migration altered the prior journal: %+v, %v", journal, err)
	}
}

func TestReadOnlyOpenDoesNotUpgradeOrAllowWrites(t *testing.T) {
	dir := privateTestDirectory(t)
	prepareVersionOne(t, dir, resource(intent.DeviceKind, "existing"))
	path := filepath.Join(dir, databaseName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if store, err := OpenReadOnly(t.Context(), dir, workspace); !errors.Is(err, ErrUnsupportedVersion) {
		if store != nil {
			store.Close()
		}
		t.Fatalf("read-only legacy open returned %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("read-only open changed the legacy database: %v", err)
	}
	if err := openTestStore(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenReadOnly(t.Context(), dir, workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Update(t.Context(), func(*Write) error {
		t.Fatal("read-only update ran the write callback")
		return nil
	}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only update returned %v", err)
	}
}

func TestFailedMigrationLeavesPreviousSchema(t *testing.T) {
	dir := privateTestDirectory(t)
	device := resource(intent.DeviceKind, "existing")
	prepareVersionOne(t, dir, device)
	db := rawDatabase(t, dir)
	execFixture(t, db, "CREATE TABLE plan (fixture TEXT)")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(t.Context(), dir, workspace)
	if store != nil {
		store.Close()
		t.Fatal("broken migration opened a store")
	}
	if err == nil {
		t.Fatal("expected a migration error")
	}
	db = rawDatabase(t, dir)
	var version, partial int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		t.Fatalf("schema version is %d, query error %v", version, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name IN ('snapshot', 'ownership')").Scan(&partial); err != nil || partial != 0 {
		t.Fatalf("migration left %d new tables, query error %v", partial, err)
	}
	var preserved int
	if err := db.QueryRow("SELECT count(*) FROM resource").Scan(&preserved); err != nil || preserved != 1 {
		t.Fatalf("migration preserved %d resources, query error %v", preserved, err)
	}
}

func TestUnsupportedAndForeignDatabasesArePreserved(t *testing.T) {
	for _, test := range []struct {
		name string
		id   int
		want error
	}{
		{"newer version", applicationID, ErrUnsupportedVersion},
		{"foreign database", 0, ErrForeignDatabase},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := privateTestDirectory(t)
			db := rawDatabase(t, dir)
			execFixture(t, db, "CREATE TABLE fixture (value TEXT)")
			execFixture(t, db, fmt.Sprintf("PRAGMA application_id = %d", test.id))
			execFixture(t, db, "PRAGMA user_version = 999")
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			assertDatabaseUnchanged(t, dir, test.want)
		})
	}
}

func TestCorruptDatabasesArePreserved(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("damaged SQLite file")} {
		dir := privateTestDirectory(t)
		if err := os.WriteFile(filepath.Join(dir, databaseName), data, 0600); err != nil {
			t.Fatal(err)
		}
		assertDatabaseUnchanged(t, dir, ErrCorrupt)
	}
	dir := privateTestDirectory(t)
	if err := openTestStore(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	db := rawDatabase(t, dir)
	execFixture(t, db, "PRAGMA foreign_keys = OFF")
	execFixture(t, db, "INSERT INTO snapshot (device, digest, captured_at) VALUES ('unknown', zeroblob(32), 'fixture')")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	assertDatabaseUnchanged(t, dir, ErrCorrupt)
}

func TestMissingTableIsRejected(t *testing.T) {
	dir := privateTestDirectory(t)
	if err := openTestStore(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	db := rawDatabase(t, dir)
	execFixture(t, db, "DROP TABLE snapshot")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	assertDatabaseUnchanged(t, dir, ErrCorrupt)
}

func prepareVersionOne(t *testing.T, dir string, id intent.ResourceID) {
	t.Helper()
	db := rawDatabase(t, dir)
	execFixture(t, db, identitySchema)
	execFixture(t, db, "INSERT INTO workspace (singleton, name) VALUES (1, ?)", workspace)
	key, err := resourceKey(workspace, id)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, db, "INSERT INTO resource (id) VALUES (?)", key)
	execFixture(t, db, fmt.Sprintf("PRAGMA application_id = %d", applicationID))
	execFixture(t, db, "PRAGMA user_version = 1")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func assertDatabaseUnchanged(t *testing.T, dir string, want error) {
	t.Helper()
	path := filepath.Join(dir, databaseName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertOpenError(t, dir, want)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("rejected database changed, read error %v", err)
	}
}

func execFixture(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}
