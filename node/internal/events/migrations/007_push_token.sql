-- One Expo push token per paired device. Not part of the event log. A token is delivery
-- plumbing, not a secret of the credential, but it is never returned by the API or logged.
-- credential_id has no foreign key: foreign_keys is never enabled, so RevokeCredential
-- deletes the row itself. token is UNIQUE so a re-paired phone is addressed once.
-- Forward-only: to undo, ship 008 with DROP TABLE push_token; never edit this file.
CREATE TABLE push_token (
  credential_id TEXT PRIMARY KEY,
  token TEXT NOT NULL UNIQUE,
  ts INTEGER NOT NULL  -- unix ms
);
