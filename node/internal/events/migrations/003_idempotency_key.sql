-- One origin row per Idempotency-Key, node-wide. Service writes the key only on an operation's
-- first row (REQUESTED, node.prompt, node.abort) after checking it under Service.mu, so this index
-- is a backstop that surfaces as events.ErrUnique. Rows written before 003 carry no key.
-- Forward-only: to lift the rule, ship 004 with DROP INDEX IF EXISTS ux_idem_key; never edit this file.
CREATE UNIQUE INDEX ux_idem_key ON events(json_extract(payload,'$.idempotency_key'))
  WHERE json_extract(payload,'$.idempotency_key') IS NOT NULL;
