-- The shared file: who the users are, and nothing they own. Times are Unix
-- milliseconds, 0 = never. EVE_MCP_SECRET_KEY is never stored (SEC-41).

CREATE TABLE users (
    id         TEXT    PRIMARY KEY, -- random, names the user's file
    name       TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    discord_id TEXT    NOT NULL UNIQUE,
    admin      INTEGER NOT NULL DEFAULT 0,
    suspended  INTEGER NOT NULL DEFAULT 0,
    removing   INTEGER NOT NULL DEFAULT 0, -- a removal that has to be finished
    epoch      INTEGER NOT NULL DEFAULT 0, -- panel sessions from an earlier one have ended
    mcp_epoch  INTEGER NOT NULL DEFAULT 0, -- MCP logins begun in an earlier one come to nothing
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

-- MCP clients that are logged in.
CREATE TABLE connections (
    id        TEXT    PRIMARY KEY,
    user_id   TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client    TEXT    NOT NULL DEFAULT '', -- the program, '' before its first call
    added_at  INTEGER NOT NULL,
    last_used INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
CREATE INDEX connections_user ON connections (user_id);

-- What they log in with, as SHA-256 only.
CREATE TABLE tokens (
    hash          BLOB    PRIMARY KEY,
    connection_id TEXT    NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    refresh       INTEGER NOT NULL,           -- 1: gets new tokens, 0: opens /mcp
    expires_at    INTEGER NOT NULL,
    replaced_at   INTEGER NOT NULL DEFAULT 0  -- of a refresh token, when it was first used
) WITHOUT ROWID;
CREATE INDEX tokens_connection ON tokens (connection_id);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE audit_log (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    at             INTEGER NOT NULL,
    user_id        TEXT    NOT NULL DEFAULT '', -- '' while nobody was identified
    listener       TEXT    NOT NULL,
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
