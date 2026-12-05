CREATE TABLE observation_payload (
    snapshot_id INTEGER PRIMARY KEY REFERENCES snapshot(id),
    version INTEGER NOT NULL CHECK (version = 1),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) BETWEEN 28 AND 16777244)
) STRICT;

CREATE TABLE adoption (
    digest BLOB PRIMARY KEY NOT NULL CHECK (length(digest) = 32),
    snapshot_id INTEGER NOT NULL REFERENCES observation_payload(snapshot_id),
    scope TEXT NOT NULL CHECK (scope <> ''),
    approved_by TEXT NOT NULL CHECK (approved_by <> ''),
    approved_at TEXT NOT NULL
) STRICT;

ALTER TABLE ownership ADD COLUMN adoption_digest BLOB REFERENCES adoption(digest)
    CHECK (adoption_digest IS NULL OR length(adoption_digest) = 32);
