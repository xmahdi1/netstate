package state

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/xmahdi1/netstate/internal/intent"
)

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
