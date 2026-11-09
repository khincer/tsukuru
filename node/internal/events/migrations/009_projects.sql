-- The folders the user registered as projects. Not part of the event log: session membership
-- is computed when a list is read, never stored here. path is absolute and cleaned, kept as the
-- user chose it; path_key is the comparison key (lowercased on Windows), so two spellings of one
-- folder are one project. created_at is RFC 3339 UTC.
-- Forward-only: to undo, ship a later migration; never edit this file.
CREATE TABLE projects (
  id         TEXT PRIMARY KEY,
  path       TEXT NOT NULL,
  path_key   TEXT NOT NULL UNIQUE,
  name       TEXT NOT NULL,
  created_at TEXT NOT NULL
);
