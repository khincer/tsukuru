-- Per-device credentials: one row per paired device, not part of the event log. Only the
-- sha256 (lowercase hex) of the credential is stored, never the credential itself.
-- Forward-only: to undo, ship 007 with DROP TABLE credential; never edit this file.
CREATE TABLE credential (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  hash TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,  -- unix ms
  last_used_at INTEGER,         -- unix ms
  revoked_at INTEGER            -- unix ms
);
