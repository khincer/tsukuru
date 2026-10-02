-- Node identity and single-instance lease: one singleton row, not part of the event log.
-- Forward-only: to undo, ship 006 with DROP TABLE node; never edit this file.
CREATE TABLE node (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  node_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  instance_id TEXT,
  pid INTEGER,
  started_at INTEGER,   -- unix ms
  heartbeat_at INTEGER  -- unix ms
);
