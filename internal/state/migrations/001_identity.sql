CREATE TABLE workspace (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    name TEXT NOT NULL CHECK (name <> '')
) STRICT;

CREATE TABLE resource (
    id TEXT PRIMARY KEY NOT NULL
) STRICT;
