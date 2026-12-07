CREATE TABLE execution_verification (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id INTEGER NOT NULL,
    position INTEGER NOT NULL,
    field TEXT NOT NULL,
    snapshot_id INTEGER REFERENCES observation_payload(snapshot_id),
    status TEXT NOT NULL CHECK (status IN ('pass', 'fail', 'unknown')),
    checked_at TEXT NOT NULL,
    CHECK (status = 'unknown' OR snapshot_id IS NOT NULL),
    FOREIGN KEY (run_id, position) REFERENCES execution_operation(run_id, position)
) STRICT;

CREATE INDEX verification_baseline ON execution_verification (run_id DESC, id DESC) WHERE status = 'pass';
