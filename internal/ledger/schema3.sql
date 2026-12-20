-- Schema version 3: files handed on to other tools (e.g. statements to fin).
CREATE TABLE handoffs (
  item_id INTEGER NOT NULL REFERENCES items(id),
  target  TEXT NOT NULL,     -- fin
  path    TEXT NOT NULL,     -- where the copy went
  at      TEXT NOT NULL,
  PRIMARY KEY (item_id, target)
);
