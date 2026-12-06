CREATE TABLE execution_run (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    plan_digest BLOB NOT NULL REFERENCES plan(digest),
    created_at TEXT NOT NULL,
    prepared INTEGER NOT NULL DEFAULT 0 CHECK (prepared IN (0, 1)),
    interrupted_at TEXT,
    finished_at TEXT
) STRICT;

CREATE UNIQUE INDEX execution_workspace_lock ON execution_run ((1)) WHERE finished_at IS NULL;

CREATE TABLE execution_operation (
    run_id INTEGER NOT NULL REFERENCES execution_run(id),
    position INTEGER NOT NULL CHECK (position >= 0),
    device TEXT NOT NULL,
    resource TEXT NOT NULL,
    intent_digest BLOB NOT NULL CHECK (length(intent_digest) = 32),
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'started', 'applied', 'not_applied', 'unknown', 'partial', 'skipped')),
    started_at TEXT,
    result_at TEXT,
    reconciled_status TEXT CHECK (reconciled_status IN ('applied', 'not_applied')),
    reconciled_at TEXT,
    evidence_digest BLOB CHECK (length(evidence_digest) = 32),
    CHECK ((started_at IS NOT NULL) = (status NOT IN ('pending', 'skipped'))),
    CHECK ((result_at IS NOT NULL) = (status NOT IN ('pending', 'started'))),
    CHECK ((reconciled_at IS NULL) = (reconciled_status IS NULL)
        AND (reconciled_at IS NULL) = (evidence_digest IS NULL)
        AND (reconciled_at IS NULL OR status IN ('unknown', 'partial'))),
    PRIMARY KEY (run_id, position)
) STRICT;
