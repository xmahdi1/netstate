package state

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
)

const jobApplicationID = 0x4e534a42
const jobSchemaVersion = 1

//go:embed job_migrations/001_jobs.sql
var jobSchema string

func prepareJobSchema(ctx context.Context, db *sql.DB, fresh bool) error {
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
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", jobApplicationID)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, jobSchema); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", jobSchemaVersion)); err != nil {
			return err
		}
	} else {
		if app != jobApplicationID {
			return ErrForeignDatabase
		}
		if version != jobSchemaVersion {
			return fmt.Errorf("%w: job schema %d", ErrUnsupportedVersion, version)
		}
		var tables int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('job', 'job_event')").Scan(&tables); err != nil {
			return err
		}
		if tables != 2 {
			return ErrCorrupt
		}
	}
	if err := checkIntegrity(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
