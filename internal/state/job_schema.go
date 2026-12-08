package state

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
)

const jobApplicationID = 0x4e534a42

//go:embed job_migrations/001_jobs.sql
var jobSchema string

//go:embed job_migrations/002_job_outcomes.sql
var jobOutcomeSchema string

//go:embed job_migrations/003_plan_previews.sql
var planPreviewSchema string

//go:embed job_migrations/004_job_approvals.sql
var approvalSchema string

//go:embed job_migrations/005_recovery_plans.sql
var recoveryPlanSchema string

var jobMigrations = [...]string{jobSchema, jobOutcomeSchema, planPreviewSchema, approvalSchema, recoveryPlanSchema}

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
	} else {
		if app != jobApplicationID {
			return ErrForeignDatabase
		}
		if version < 1 || version > len(jobMigrations) {
			return fmt.Errorf("%w: job schema %d", ErrUnsupportedVersion, version)
		}
		var tables int
		expected := 2
		if version >= 4 {
			expected++
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('job', 'job_event', 'job_approval')").Scan(&tables); err != nil {
			return err
		}
		if tables != expected {
			return ErrCorrupt
		}
	}
	if err := checkIntegrity(ctx, tx); err != nil {
		return err
	}
	for version < len(jobMigrations) {
		if _, err := tx.ExecContext(ctx, jobMigrations[version]); err != nil {
			return fmt.Errorf("migrate job schema to %d: %w", version+1, err)
		}
		version++
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
			return err
		}
	}
	if err := recoverInterruptedJobs(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
