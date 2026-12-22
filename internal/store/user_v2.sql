-- From version 1 to 2.
ALTER TABLE characters ADD COLUMN options TEXT NOT NULL DEFAULT '';

-- The newest state of one kind of data, as JSON.
CREATE TABLE documents (
    character_id INTEGER NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    body         BLOB    NOT NULL,
    updated_at   INTEGER NOT NULL,
    PRIMARY KEY (character_id, name)
) WITHOUT ROWID;

-- What EVE stops listing after a while, one row each, as JSON. It is kept.
CREATE TABLE records (
    character_id INTEGER NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    kind         TEXT    NOT NULL,
    id           INTEGER NOT NULL,
    at           INTEGER NOT NULL,
    body         BLOB    NOT NULL,
    PRIMARY KEY (character_id, kind, id)
);
CREATE INDEX records_at ON records (character_id, kind, at);

-- Names of characters, corporations, stations, structures and so on.
-- An empty name means that EVE did not give one.
CREATE TABLE names (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL,
    category   TEXT    NOT NULL DEFAULT '',
    system_id  INTEGER NOT NULL DEFAULT 0, -- of a structure
    updated_at INTEGER NOT NULL
);

-- What a program wants to do in the game and the user has to approve.
CREATE TABLE actions (
    id           TEXT    PRIMARY KEY, -- random
    character_id INTEGER NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    kind         TEXT    NOT NULL,
    body         BLOB    NOT NULL, -- JSON of what will be sent
    state        TEXT    NOT NULL, -- waiting, running, done, failed, rejected
    result       TEXT    NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    decided_at   INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
