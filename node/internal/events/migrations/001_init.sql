CREATE TABLE events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT, ts TEXT NOT NULL, type TEXT NOT NULL,
  project_id TEXT, session_id TEXT, correlation_id TEXT, causation_id INTEGER,
  payload TEXT NOT NULL CHECK(json_valid(payload)));
CREATE INDEX ix_corr ON events(correlation_id, seq);
-- one ACCEPTED per permission id forever; P1 scopes this for retry-after-FAILED
CREATE UNIQUE INDEX ux_perm_resolved ON events(json_extract(payload,'$.permission_id'))
  WHERE type='command.transitioned' AND json_extract(payload,'$.state')='ACCEPTED';
CREATE TRIGGER no_upd BEFORE UPDATE ON events BEGIN SELECT RAISE(ABORT,'append-only'); END;
CREATE TRIGGER no_del BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT,'append-only'); END;
