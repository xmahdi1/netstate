CREATE TABLE job_approval (
    id TEXT PRIMARY KEY NOT NULL,
    workspace_id TEXT NOT NULL,
    plan_id TEXT NOT NULL CHECK (length(plan_id) = 64),
    policy_digest TEXT NOT NULL CHECK (length(policy_digest) = 64),
    actor TEXT NOT NULL,
    allow_high_risk INTEGER NOT NULL CHECK (allow_high_risk IN (0, 1)),
    issued_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_digest BLOB NOT NULL CHECK (length(request_digest) = 32),
    job_id TEXT UNIQUE REFERENCES job(id),
    UNIQUE (workspace_id, actor, plan_id, idempotency_key)
) STRICT;

CREATE UNIQUE INDEX one_apply_per_plan ON job_approval (workspace_id, plan_id)
WHERE job_id IS NOT NULL;
