-- Schema version 4: model trials. The same sample of units goes to each
-- eligible local model; muninn keeps only counts and timings, never output.
CREATE TABLE trials (
  id             INTEGER PRIMARY KEY,
  recipe         TEXT NOT NULL,
  prompt_version TEXT NOT NULL,
  n_units        INTEGER NOT NULL,
  dir            TEXT NOT NULL,      -- rendered inputs, relative to the vault; removed once collected
  created_at     TEXT NOT NULL
);

CREATE TABLE trial_tasks (
  id           INTEGER PRIMARY KEY,
  trial_id     INTEGER NOT NULL REFERENCES trials(id),
  model        TEXT NOT NULL,
  part         INTEGER NOT NULL,
  task_id      TEXT NOT NULL,
  n_items      INTEGER NOT NULL,
  state        TEXT NOT NULL,      -- submitted | collected
  verdict      TEXT NOT NULL DEFAULT '',
  ok           INTEGER NOT NULL DEFAULT 0,   -- items the checker judged correct
  wrong        INTEGER NOT NULL DEFAULT 0,   -- items it judged wrong
  unchecked    INTEGER NOT NULL DEFAULT 0,
  errors       INTEGER NOT NULL DEFAULT 0,   -- items with no usable result
  exec_seconds REAL NOT NULL DEFAULT 0,      -- time the pinned model spent executing
  out_tokens   INTEGER NOT NULL DEFAULT 0,
  exec_rounds  INTEGER NOT NULL DEFAULT 0,   -- execute attempts; more than 1 means redos
  submitted_at TEXT NOT NULL,
  collected_at TEXT
);
CREATE INDEX trial_tasks_trial ON trial_tasks(trial_id);
