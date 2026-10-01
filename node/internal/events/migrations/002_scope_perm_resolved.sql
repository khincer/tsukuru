-- 001's "one ACCEPTED per permission id forever" is superseded by this file: retry after
-- FAILED or CANCELLED is now reachable. At most one live command per permission is still
-- enforced, in Service.Approve rather than by an index. 001 itself is left byte-identical
-- because it is already applied to existing databases.
DROP INDEX IF EXISTS ux_perm_resolved;