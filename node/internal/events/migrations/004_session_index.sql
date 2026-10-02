-- Session lookup for Store.SessionProject (newest non-null project of a session) and OpenCommands.
-- Forward-only: to drop it, ship 005 with DROP INDEX IF EXISTS ix_session; never edit this file.
CREATE INDEX ix_session ON events(session_id, seq);
