-- Schema version 2: the work queue that feeds local models via MachineFriends.

-- A unit is the right-sized piece for one model call: an email thread (or
-- one year of a very long one), later a document, a day of photos.
CREATE TABLE work_units (
  id         INTEGER PRIMARY KEY,
  unit_key   TEXT NOT NULL UNIQUE,      -- e.g. "thread:<key>" or "thread:<key>#2014"
  recipe     TEXT NOT NULL,             -- which recipe handles it (see internal/work)
  item_ids   TEXT NOT NULL,             -- JSON array of items.id
  n_items    INTEGER NOT NULL,
  chars      INTEGER NOT NULL,          -- text size before condensing
  profile    TEXT NOT NULL DEFAULT '{}',-- what triage measured (JSON, content-free)
  priority   INTEGER NOT NULL DEFAULT 0,
  state      TEXT NOT NULL,             -- pending | submitted | done | parked
  attempts   INTEGER NOT NULL DEFAULT 0,
  batch_id   INTEGER,
  updated_at TEXT NOT NULL
);
CREATE INDEX work_units_pick ON work_units(state, priority DESC);

-- A batch is one MachineFriends data task.
CREATE TABLE work_batches (
  id           INTEGER PRIMARY KEY,
  task_id      TEXT NOT NULL DEFAULT '',
  recipe       TEXT NOT NULL,
  model        TEXT NOT NULL,
  rigor        TEXT NOT NULL,
  n_units      INTEGER NOT NULL,
  dir          TEXT NOT NULL,           -- relative to the vault
  submitted_at TEXT NOT NULL,
  finished_at  TEXT NOT NULL DEFAULT '',
  state        TEXT NOT NULL,           -- submitted | collected | failed
  verdict      TEXT NOT NULL DEFAULT '',
  confidence   REAL,
  n_ok         INTEGER NOT NULL DEFAULT 0,
  n_redo       INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE kv (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL
);
