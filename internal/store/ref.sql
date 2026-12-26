-- EVE's public data: items, skills, blueprints, planets. The only file that is
-- not encrypted.

CREATE TABLE ref_types (
    id              INTEGER PRIMARY KEY,
    name            TEXT    NOT NULL,
    group_id        INTEGER NOT NULL,
    group_name      TEXT    NOT NULL DEFAULT '',
    category_id     INTEGER NOT NULL,
    published       INTEGER NOT NULL,
    volume          REAL    NOT NULL DEFAULT 0,
    packaged_volume REAL    NOT NULL DEFAULT 0,
    capacity        REAL    NOT NULL DEFAULT 0,
    required_skills TEXT    NOT NULL DEFAULT '{}', -- JSON: skill ID -> level, direct only
    slot            INTEGER NOT NULL DEFAULT 0,    -- dogma effect of the slot a module goes into
    market_group    INTEGER NOT NULL DEFAULT 0     -- 0 for what the market does not trade
);
CREATE INDEX ref_types_name ON ref_types (lower(name));

CREATE TABLE ref_skills (
    id             INTEGER PRIMARY KEY,
    primary_attr   INTEGER NOT NULL,
    secondary_attr INTEGER NOT NULL,
    rank           INTEGER NOT NULL,
    job_time_bonus REAL    NOT NULL DEFAULT 0
);

-- What implants add to attributes; those that add nothing are left out.
CREATE TABLE ref_implants (
    id           INTEGER PRIMARY KEY,
    charisma     INTEGER NOT NULL,
    intelligence INTEGER NOT NULL,
    memory       INTEGER NOT NULL,
    perception   INTEGER NOT NULL,
    willpower    INTEGER NOT NULL
);

CREATE TABLE ref_blueprints (
    id        INTEGER NOT NULL,
    activity  TEXT    NOT NULL,
    seconds   INTEGER NOT NULL,
    max_runs  INTEGER NOT NULL,
    materials TEXT    NOT NULL, -- JSON: item ID -> quantity
    skills    TEXT    NOT NULL, -- JSON: skill ID -> level
    PRIMARY KEY (id, activity)
) WITHOUT ROWID;

CREATE TABLE ref_products (
    type_id      INTEGER NOT NULL,
    activity     TEXT    NOT NULL,
    blueprint_id INTEGER NOT NULL,
    quantity     INTEGER NOT NULL,
    probability  REAL    NOT NULL,
    PRIMARY KEY (type_id, activity, blueprint_id)
) WITHOUT ROWID;
CREATE INDEX ref_products_blueprint ON ref_products (blueprint_id, activity);

CREATE TABLE ref_schematics (
    id      INTEGER PRIMARY KEY,
    name    TEXT    NOT NULL,
    seconds INTEGER NOT NULL,
    inputs  TEXT    NOT NULL, -- JSON: item ID -> quantity
    outputs TEXT    NOT NULL
);

CREATE TABLE ref_systems (
    id        INTEGER PRIMARY KEY,
    name      TEXT    NOT NULL,
    security  REAL    NOT NULL,
    region_id INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX ref_systems_name ON ref_systems (lower(name));

CREATE TABLE ref_regions (
    id   INTEGER PRIMARY KEY,
    name TEXT NOT NULL
);

-- Stargates, as pairs of solar systems. Each is there in both directions.
CREATE TABLE ref_gates (
    from_id INTEGER NOT NULL,
    to_id   INTEGER NOT NULL,
    PRIMARY KEY (from_id, to_id)
) WITHOUT ROWID;

-- NPC stations.
CREATE TABLE ref_stations (
    id         INTEGER PRIMARY KEY,
    system_id  INTEGER NOT NULL,
    name       TEXT    NOT NULL,
    market     INTEGER NOT NULL,
    factory    INTEGER NOT NULL,
    laboratory INTEGER NOT NULL
);
CREATE INDEX ref_stations_system ON ref_stations (system_id);

CREATE TABLE ref_planets (
    id        INTEGER PRIMARY KEY,
    system_id INTEGER NOT NULL,
    number    INTEGER NOT NULL
);

CREATE TABLE ref_moons (
    id        INTEGER PRIMARY KEY,
    planet_id INTEGER NOT NULL,
    number    INTEGER NOT NULL
);

CREATE TABLE ref_meta (
    id    INTEGER PRIMARY KEY CHECK (id = 1),
    build TEXT NOT NULL
);
