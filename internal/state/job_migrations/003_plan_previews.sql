ALTER TABLE job ADD COLUMN plan_id TEXT NOT NULL DEFAULT '';

CREATE INDEX job_plan_preview ON job (workspace_id, plan_id)
WHERE kind = 'plan' AND state = 'succeeded' AND plan_id <> '';
