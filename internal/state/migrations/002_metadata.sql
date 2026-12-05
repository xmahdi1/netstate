CREATE TABLE snapshot (
    id INTEGER PRIMARY KEY,
    device TEXT NOT NULL REFERENCES resource(id),
    digest BLOB NOT NULL CHECK (length(digest) = 32),
    captured_at TEXT NOT NULL
) STRICT;

CREATE TABLE ownership (
    device TEXT NOT NULL REFERENCES resource(id),
    resource TEXT NOT NULL REFERENCES resource(id),
    field TEXT NOT NULL CHECK (field <> ''),
    claimed_at TEXT NOT NULL,
    PRIMARY KEY (device, resource, field)
) STRICT;

CREATE TABLE plan (
    digest BLOB PRIMARY KEY NOT NULL CHECK (length(digest) = 32),
    created_at TEXT NOT NULL
) STRICT;
