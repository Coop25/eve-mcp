-- The shared file: who the users are, and nothing they own. Times are Unix
-- milliseconds, 0 = never. EVE_MCP_SECRET_KEY is never stored (SEC-41).

CREATE TABLE users (
    id         TEXT    PRIMARY KEY, -- random, names the user's file
    name       TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    discord_id TEXT    NOT NULL UNIQUE,
    client_id  TEXT    NOT NULL UNIQUE, -- of the user's Cloudflare Access service token
    admin      INTEGER NOT NULL DEFAULT 0,
    suspended  INTEGER NOT NULL DEFAULT 0,
    removing   INTEGER NOT NULL DEFAULT 0, -- a removal that has to be finished
    token_hash BLOB,                       -- SHA-256 of the MCP token, NULL before the first
    epoch      INTEGER NOT NULL DEFAULT 0, -- panel sessions from an earlier one have ended
    added_at   INTEGER NOT NULL,
    last_mcp   INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
CREATE UNIQUE INDEX users_one_admin ON users (admin) WHERE admin = 1;

-- Every character has one owner.
CREATE TABLE claims (
    character_id INTEGER PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE
);
CREATE INDEX claims_user ON claims (user_id);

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
    user_id        TEXT    NOT NULL DEFAULT '', -- '' while nobody was identified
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
CREATE INDEX audit_log_user ON audit_log (user_id, id);

-- Addresses refused until they are removed on the panel.
CREATE TABLE bans (
    addr    TEXT    PRIMARY KEY, -- an IPv4 address or an IPv6 /64
    reason  TEXT    NOT NULL,
    country TEXT    NOT NULL,
    at      INTEGER NOT NULL
) WITHOUT ROWID;
