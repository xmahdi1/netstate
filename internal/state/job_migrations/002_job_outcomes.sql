ALTER TABLE job ADD COLUMN output TEXT NOT NULL DEFAULT '';
ALTER TABLE job ADD COLUMN problem_code TEXT NOT NULL DEFAULT '';
ALTER TABLE job ADD COLUMN run_id INTEGER NOT NULL DEFAULT 0 CHECK (run_id >= 0);

CREATE UNIQUE INDEX active_workspace_job ON job (workspace_id)
WHERE state IN ('running', 'cancel_requested');
