-- eve-mcp schema, version 1. Times are Unix milliseconds, 0 = never.
-- EVE_MCP_SECRET_KEY is never stored here (SEC-41).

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
    refresh_token    BLOB    NOT NULL,            -- AES-256-GCM: nonce || ciphertext
    added_at         INTEGER NOT NULL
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

CREATE TABLE ref_types (
    id              INTEGER PRIMARY KEY,
    name            TEXT    NOT NULL,
    group_id        INTEGER NOT NULL,
    group_name      TEXT    NOT NULL DEFAULT '',
    category_id     INTEGER NOT NULL,
    published       INTEGER NOT NULL,
    required_skills TEXT    NOT NULL DEFAULT '{}' -- JSON: skill ID -> level, direct only
);
CREATE INDEX ref_types_name ON ref_types (lower(name));

CREATE TABLE ref_skills (
    id             INTEGER PRIMARY KEY,
    primary_attr   INTEGER NOT NULL,
    secondary_attr INTEGER NOT NULL,
    rank           INTEGER NOT NULL
);

CREATE TABLE ref_meta (
    id    INTEGER PRIMARY KEY CHECK (id = 1),
    build TEXT NOT NULL
);

CREATE TABLE audit_log (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    at             INTEGER NOT NULL,
    listener       TEXT    NOT NULL,
    access_name    TEXT    NOT NULL DEFAULT '',
    source_ip      TEXT    NOT NULL DEFAULT '',
    country        TEXT    NOT NULL DEFAULT '',
    tool           TEXT    NOT NULL DEFAULT '',
    outcome        TEXT    NOT NULL,
    args           TEXT    NOT NULL DEFAULT '',
    response_bytes INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX audit_log_at ON audit_log (at);

-- Addresses the public listener refuses until they are removed on the panel.
CREATE TABLE bans (
    addr    TEXT    PRIMARY KEY, -- an IPv4 address or an IPv6 /64
    reason  TEXT    NOT NULL,
    country TEXT    NOT NULL,
    at      INTEGER NOT NULL
) WITHOUT ROWID;
