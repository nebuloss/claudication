-- Version 46 to 47: granular MCP authorization replaces the two switches.
--
-- agent_manage and agent_budget were too coarse: managing a client lumped
-- rebinding its model names, adding names and rewriting its config into one
-- grant. They become a set of per-capability grants in client_grants, one row
-- per capability an operator allows (internal/service/clients, Capabilities):
-- bindings, names, config, budgets. A client with agent_manage on becomes
-- bindings + names + config; agent_budget on becomes budgets.
--
-- clients is rebuilt to drop the two columns, as 033, 037, 039 and 046 did and
-- for the reason they give: TestUpgradeMatchesFreshSchema compares SQLite's
-- stored CREATE text, which ALTER cannot reshape. client_slots is clients'
-- child, so it is set aside first and dropped before it, lest renaming clients
-- rewrite the child's foreign key to the legacy table. The CREATE statements
-- below are schema.sql's at version 47, copied in; do not edit them, they are
-- what this step made.

------------------------------------------------------------------ set aside
ALTER TABLE client_slots RENAME TO legacy_client_slots;
ALTER TABLE clients      RENAME TO legacy_clients;

------------------------------------------------------------------ create
CREATE TABLE clients (
    key_id      TEXT    PRIMARY KEY REFERENCES api_keys (id) ON DELETE CASCADE,
    type        TEXT    NOT NULL,
    -- How it names models: binding, its own slot names (every typed client);
    -- direct, real model ids less api_key_models_off (a custom one may).
    -- Switching keeps both: the slots and the switches stay stored.
    mode        TEXT    NOT NULL DEFAULT 'binding' CHECK (mode IN ('binding', 'direct')),
    -- Set while the operator has the client switched off: its key is refused
    -- before anything is routed.
    disabled_at   INTEGER,
    -- When the client was first set up with its key: its install command
    -- fetched, or its first request made. The page stops offering the key
    -- and the install command from then on, until the key is regenerated,
    -- which clears it. Stored rather than read off the request log, which
    -- prunes and can be switched off.
    configured_at INTEGER,
    -- Whether its chats are named: read off the client's own naming request
    -- for a type that names its sessions, asked for under its own key on the
    -- chat's own model for any other. On unless switched off.
    name_chats    INTEGER NOT NULL DEFAULT 1,
    -- Whether a request of its carrying more than 20 images has every image
    -- capped at 2000 px, which Claude refuses it over otherwise
    -- (internal/relay/passes, ShrinkImages). Off unless switched on: it
    -- re-encodes the client's own pictures.
    fit_images    INTEGER NOT NULL DEFAULT 0,
    -- The address its machine was set up with: the base the last install or
    -- update command it fetched wrote into its files. The MCP server's
    -- update_config writes that one again rather than guess one from the
    -- request, which behind a proxy can name an address the client cannot
    -- reach. '' until a command is fetched.
    base          TEXT    NOT NULL DEFAULT '',
    -- The colour it wears (store.Accents), which tells it from another client
    -- of its type. Handed out when it is made, the first its type's others do
    -- not wear (043).
    accent        TEXT    NOT NULL DEFAULT ''
) WITHOUT ROWID;

CREATE TABLE client_slots (
    key_id     TEXT    NOT NULL REFERENCES clients (key_id) ON DELETE CASCADE,
    slot       TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    model      TEXT    NOT NULL DEFAULT '',
    follows    TEXT    NOT NULL DEFAULT '',
    -- The order a custom client's own slots were added in.
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (key_id, slot),
    UNIQUE (key_id, name),
    CHECK ((model = '') <> (follows = ''))
) WITHOUT ROWID;

CREATE TABLE client_grants (
    key_id     TEXT NOT NULL REFERENCES clients (key_id) ON DELETE CASCADE,
    capability TEXT NOT NULL,
    PRIMARY KEY (key_id, capability)
) WITHOUT ROWID;

------------------------------------------------------------------ copy
INSERT INTO clients (key_id, type, mode, disabled_at, configured_at, name_chats, fit_images, base, accent)
SELECT key_id, type, mode, disabled_at, configured_at, name_chats, fit_images, base, accent
  FROM legacy_clients;

INSERT INTO client_slots (key_id, slot, name, model, follows, created_at, updated_at)
SELECT key_id, slot, name, model, follows, created_at, updated_at FROM legacy_client_slots;

-- Managing a client was binding names, adding names and config together.
INSERT INTO client_grants (key_id, capability) SELECT key_id, 'bindings' FROM legacy_clients WHERE agent_manage = 1;
INSERT INTO client_grants (key_id, capability) SELECT key_id, 'names'    FROM legacy_clients WHERE agent_manage = 1;
INSERT INTO client_grants (key_id, capability) SELECT key_id, 'config'   FROM legacy_clients WHERE agent_manage = 1;
INSERT INTO client_grants (key_id, capability) SELECT key_id, 'budgets'  FROM legacy_clients WHERE agent_budget = 1;

------------------------------------------------------------------ drop
DROP TABLE legacy_client_slots;
DROP TABLE legacy_clients;
