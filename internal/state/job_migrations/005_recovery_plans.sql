DROP INDEX job_plan_preview;

CREATE INDEX job_plan_preview ON job (workspace_id, plan_id)
WHERE kind IN ('plan', 'recovery_plan') AND state = 'succeeded' AND plan_id <> '';
