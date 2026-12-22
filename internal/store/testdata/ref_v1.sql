-- EVE's public item and skill list. The only file that is not encrypted.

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
