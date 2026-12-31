-- Version 47 to 48: MCP grants become classes, not per-tool capabilities.
--
-- 047 made one grant each for binding names, adding names, config and budgets.
-- The redesign (docs/design-mcp.md) groups the write tools into classes of the
-- client: bindings and names are one domain, Models; budgets become Spend; and
-- two new classes, Chats and Preferences, start ungranted. So the stored keys
-- move:
--
--   bindings, names -> models      (one row; a client that had both collapses)
--   budgets         -> spend
--   config                          (kept)
--
-- A data migration only: client_grants' shape does not change, so schema.sql
-- is untouched and this adds no table. INSERT OR IGNORE first, then drop the
-- old rows, so a client holding both bindings and names lands a single models
-- row rather than colliding on the (key_id, capability) primary key.

INSERT OR IGNORE INTO client_grants (key_id, capability)
SELECT key_id, 'models' FROM client_grants WHERE capability IN ('bindings', 'names');
DELETE FROM client_grants WHERE capability IN ('bindings', 'names');

UPDATE client_grants SET capability = 'spend' WHERE capability = 'budgets';
