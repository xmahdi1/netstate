package state

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"

	"github.com/xmahdi1/netstate/internal/intent"
)

// applicationID identifies NetState's file format independently of user_version.
const applicationID = 0x4e535454

//go:embed migrations/001_identity.sql
var identitySchema string

//go:embed migrations/002_metadata.sql
var metadataSchema string

//go:embed migrations/003_observation_adoption.sql
var observationSchema string

//go:embed migrations/004_operation_journal.sql
var journalSchema string

//go:embed migrations/005_recovery.sql
var recoverySchema string

//go:embed migrations/006_execution_readback.sql
var executionReadbackSchema string

//go:embed migrations/007_execution_verification.sql
var executionVerificationSchema string

var migrations = [...]string{identitySchema, metadataSchema, observationSchema, journalSchema, recoverySchema, executionReadbackSchema, executionVerificationSchema}

func prepareSchema(ctx context.Context, db *sql.DB, workspace intent.Name, fresh, readOnly bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var app, version int
	if err := tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if fresh {
		if app != 0 || version != 0 {
			return ErrForeignDatabase
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", applicationID)); err != nil {
			return err
		}
	} else {
		if app != applicationID {
			return ErrForeignDatabase
		}
		if version < 1 || version > len(migrations) {
			return fmt.Errorf("%w: %d", ErrUnsupportedVersion, version)
		}
		if err := checkTables(ctx, tx, version); err != nil {
			return err
		}
		var storedWorkspace intent.Name
		if err := tx.QueryRowContext(ctx, "SELECT name FROM workspace WHERE singleton = 1").Scan(&storedWorkspace); err != nil {
			if err == sql.ErrNoRows {
				return ErrCorrupt
			}
			return err
		}
		if storedWorkspace != workspace {
			return ErrWorkspaceMismatch
		}
	}
	if err := checkIntegrity(ctx, tx); err != nil {
		return err
	}
	if readOnly && version != len(migrations) {
		return fmt.Errorf("%w: schema %d requires an upgrade before inspection", ErrUnsupportedVersion, version)
	}
	for version < len(migrations) {
		if _, err := tx.ExecContext(ctx, migrations[version]); err != nil {
			return fmt.Errorf("migrate to schema %d: %w", version+1, err)
		}
		version++
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
			return err
		}
	}
	if fresh {
		if _, err := tx.ExecContext(ctx, "INSERT INTO workspace (singleton, name) VALUES (1, ?)", workspace); err != nil {
			return err
		}
	} else if !readOnly {
		if err := recoverInterruptedRun(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func checkTables(ctx context.Context, tx *sql.Tx, version int) error {
	query := "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('workspace', 'resource')"
	want := 2
	switch {
	case version >= 7:
		query = "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('workspace', 'resource', 'snapshot', 'ownership', 'plan', 'observation_payload', 'adoption', 'execution_run', 'execution_operation', 'execution_verification')"
		want = 10
	case version >= 4:
		query = "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('workspace', 'resource', 'snapshot', 'ownership', 'plan', 'observation_payload', 'adoption', 'execution_run', 'execution_operation')"
		want = 9
	case version >= 3:
		query = "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('workspace', 'resource', 'snapshot', 'ownership', 'plan', 'observation_payload', 'adoption')"
		want = 7
	case version == 2:
		query = "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('workspace', 'resource', 'snapshot', 'ownership', 'plan')"
		want = 5
	}
	var count int
	if err := tx.QueryRowContext(ctx, query).Scan(&count); err != nil {
		return err
	}
	if count != want {
		return ErrCorrupt
	}
	return nil
}

func checkIntegrity(ctx context.Context, tx *sql.Tx) error {
	var result string
	if err := tx.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return ErrCorrupt
	}
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return ErrCorrupt
	}
	return rows.Err()
}
