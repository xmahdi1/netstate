CREATE TABLE job (
    position INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    workspace_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN (
        'compilation', 'discovery', 'plan', 'drift_check',
        'apply', 'verification', 'recovery_plan', 'reconciliation'
    )),
    target TEXT NOT NULL,
    actor TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_digest BLOB NOT NULL CHECK (length(request_digest) = 32),
    payload BLOB NOT NULL CHECK (length(payload) BETWEEN 1 AND 1048576),
    revision TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN (
        'queued', 'running', 'cancel_requested', 'canceled', 'succeeded', 'failed', 'needs_intervention'
    )),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (workspace_id, actor, kind, target, idempotency_key)
) STRICT;

CREATE INDEX queued_job ON job (position) WHERE state = 'queued';

CREATE TABLE job_event (
    job_id TEXT NOT NULL REFERENCES job(id),
    sequence INTEGER NOT NULL CHECK (sequence > 0),
    time TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN (
        'queued', 'running', 'cancel_requested', 'canceled', 'succeeded', 'failed', 'needs_intervention'
    )),
    PRIMARY KEY (job_id, sequence)
) STRICT;
