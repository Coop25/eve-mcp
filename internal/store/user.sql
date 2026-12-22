-- One user's own file. Times are Unix milliseconds, 0 = never.

-- Whose file this is; opening it as anybody else fails.
CREATE TABLE owner (
    id      INTEGER PRIMARY KEY CHECK (id = 1),
    user_id TEXT NOT NULL
);

CREATE TABLE characters (
    id               INTEGER PRIMARY KEY,
    name             TEXT    NOT NULL,
    corporation_id   INTEGER NOT NULL DEFAULT 0,
    alliance_id      INTEGER NOT NULL DEFAULT 0,
    corporation_name TEXT    NOT NULL DEFAULT '',
    alliance_name    TEXT    NOT NULL DEFAULT '',
    account_label    TEXT    NOT NULL DEFAULT '',
    scopes           TEXT    NOT NULL DEFAULT '', -- space-joined
    token_status     TEXT    NOT NULL,
    refresh_token    BLOB    NOT NULL,            -- AES-256-GCM under the user's own key: nonce || ciphertext
    added_at         INTEGER NOT NULL,
    options          TEXT    NOT NULL DEFAULT ''  -- space-joined, see package perms
);

CREATE TABLE skills (
    character_id  INTEGER NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    skill_id      INTEGER NOT NULL,
    trained_level INTEGER NOT NULL,
    active_level  INTEGER NOT NULL,
    sp            INTEGER NOT NULL,
    PRIMARY KEY (character_id, skill_id)
) WITHOUT ROWID;

CREATE TABLE character_skill_totals (
    character_id   INTEGER PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    total_sp       INTEGER NOT NULL,
    unallocated_sp INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);

CREATE TABLE attributes (
    character_id INTEGER PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    charisma     INTEGER NOT NULL,
    intelligence INTEGER NOT NULL,
    memory       INTEGER NOT NULL,
    perception   INTEGER NOT NULL,
    willpower    INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE TABLE skill_queue (
    character_id      INTEGER NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    position          INTEGER NOT NULL,
    skill_id          INTEGER NOT NULL,
    finished_level    INTEGER NOT NULL,
    start_date        INTEGER, -- NULL while paused
    finish_date       INTEGER,
    level_start_sp    INTEGER NOT NULL DEFAULT 0,
    level_end_sp      INTEGER NOT NULL DEFAULT 0,
    training_start_sp INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, position)
) WITHOUT ROWID;

-- An empty queue has no skill_queue rows, so its sync time lives here.
CREATE TABLE skill_queue_meta (
    character_id INTEGER PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    updated_at   INTEGER NOT NULL
);

CREATE TABLE sync_state (
    character_id INTEGER NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    endpoint     TEXT    NOT NULL,
    etag         TEXT    NOT NULL DEFAULT '',
    expires_at   INTEGER NOT NULL DEFAULT 0,
    last_ok      INTEGER NOT NULL DEFAULT 0,
    last_error   TEXT    NOT NULL DEFAULT '',
    failures     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, endpoint)
) WITHOUT ROWID;

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;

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
