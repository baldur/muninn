-- muninn ledger, schema version 1.
-- The ledger is the single source of truth for what has been gathered,
-- where every piece came from, and what local models derived from it.

-- One row per delivery that came through the inbox (a Takeout zip, an mbox,
-- a Strava export, a pilot summaries file). Identified by content hash, so
-- the same file dropped twice is recognised.
CREATE TABLE exports (
  id            INTEGER PRIMARY KEY,
  sha256        TEXT NOT NULL UNIQUE,
  provider      TEXT NOT NULL,
  account       TEXT NOT NULL DEFAULT '',
  adapter       TEXT NOT NULL,
  original_name TEXT NOT NULL,
  raw_path      TEXT NOT NULL,          -- relative to the vault
  size          INTEGER NOT NULL,
  pulled_at     TEXT NOT NULL,          -- YYYY-MM-DD: when you got it from the provider
  ingested_at   TEXT NOT NULL,          -- RFC 3339
  status        TEXT NOT NULL,          -- extracting | ingested | stored | failed
  item_count    INTEGER NOT NULL DEFAULT 0,
  deriv_count   INTEGER NOT NULL DEFAULT 0,
  error         TEXT NOT NULL DEFAULT ''
);

-- One row per thing in your life: an email, an activity, a photo, a
-- transaction, a document. (provider, external_id) is unique, so a newer
-- export of the same account only adds what is new.
CREATE TABLE items (
  id          INTEGER PRIMARY KEY,
  export_id   INTEGER NOT NULL REFERENCES exports(id),
  provider    TEXT NOT NULL,
  kind        TEXT NOT NULL,
  external_id TEXT NOT NULL,
  ts          TEXT NOT NULL DEFAULT '',  -- RFC 3339, '' when unknown
  ts_end      TEXT NOT NULL DEFAULT '',
  year        INTEGER,                   -- NULL when undated
  month       INTEGER,
  title       TEXT NOT NULL DEFAULT '',
  body        TEXT NOT NULL DEFAULT '',
  people      TEXT NOT NULL DEFAULT '[]', -- JSON array
  place       TEXT NOT NULL DEFAULT '',
  locator     TEXT NOT NULL DEFAULT '',   -- where in the raw file: offset, zip path, row
  thread_key  TEXT NOT NULL DEFAULT '',
  alt_key     TEXT NOT NULL DEFAULT '',
  sensitivity TEXT NOT NULL DEFAULT '',   -- '', finance, health, third-party ...
  meta        TEXT NOT NULL DEFAULT '{}', -- JSON object
  UNIQUE (provider, external_id)
);
CREATE INDEX items_year ON items(provider, year, month);
CREATE INDEX items_thread ON items(thread_key);
CREATE INDEX items_alt ON items(alt_key);

-- Anything a model produced: summaries, captions, transcripts, labels.
-- Linked to an item directly, or to a key (e.g. "thread:<id>") that items share.
CREATE TABLE derivations (
  id             INTEGER PRIMARY KEY,
  export_id      INTEGER REFERENCES exports(id), -- set when imported from a file
  item_id        INTEGER REFERENCES items(id),
  target_key     TEXT NOT NULL DEFAULT '',
  kind           TEXT NOT NULL,
  model          TEXT NOT NULL,
  prompt_version TEXT NOT NULL,
  content        TEXT NOT NULL,                  -- JSON
  confidence     REAL,
  created_at     TEXT NOT NULL,
  UNIQUE (target_key, kind, model, prompt_version)
);
CREATE INDEX derivations_target ON derivations(target_key);

-- Data requests you have made, so overdue exports show up.
CREATE TABLE requests (
  id           INTEGER PRIMARY KEY,
  provider     TEXT NOT NULL,
  account      TEXT NOT NULL DEFAULT '',
  requested_at TEXT NOT NULL,   -- YYYY-MM-DD
  note         TEXT NOT NULL DEFAULT '',
  export_id    INTEGER REFERENCES exports(id)  -- set when the export arrives
);

-- Live collections indexed in place (photo vaults, S3 prefixes). Filled later.
CREATE TABLE pointers (
  id           INTEGER PRIMARY KEY,
  provider     TEXT NOT NULL,
  uri          TEXT NOT NULL UNIQUE,
  last_scan_at TEXT NOT NULL DEFAULT '',
  note         TEXT NOT NULL DEFAULT ''
);

-- Cache of inbox file hashes so `muninn inbox` doesn't rehash big files.
CREATE TABLE inbox_hashes (
  path   TEXT PRIMARY KEY,
  size   INTEGER NOT NULL,
  mtime  INTEGER NOT NULL,
  sha256 TEXT NOT NULL
);
