-- Version 44 to 45: a run and the agent within it, on every usage row.
--
-- An orchestrator runs a fleet of agents that may span machines and keys. The
-- gateway can already tell a key's sessions apart by conversation_id, but
-- neither key nor conversation links an agent on one box, under one key, to a
-- peer on another box under another -- so there was no way to sum or gate the
-- spend of a whole run across them. These two columns are that link: a run id
-- and an agent label read off the inference request (X-Claudication-Run /
-- -Agent, or a W3C traceparent) and recorded, independent of key and session,
-- so a run's spend groups and a per-run budget enforces across the keys that
-- carry it (internal/service/limits, Runs; internal/httpapi/agent). '' for
-- every existing row: no request before this carried one.
--
-- Rebuilt, not altered, for the reason 033/037/039 give: a column added with
-- ALTER TABLE lands in SQLite's CREATE text without the comment schema.sql
-- gives it, and TestUpgradeMatchesFreshSchema compares that text. The CREATE
-- below is schema.sql's at version 45, copied in; do not edit it, it is what
-- this step made. usage_events is nobody's child; its indexes go first, since
-- index names are global.

------------------------------------------------------------------ set aside
DROP INDEX idx_usage_at;
DROP INDEX idx_usage_conversation;
DROP INDEX idx_usage_error_code;
DROP INDEX idx_usage_rejected;
ALTER TABLE usage_events RENAME TO legacy_usage_events;

------------------------------------------------------------------ create
CREATE TABLE usage_events (
    id                 INTEGER PRIMARY KEY,
    -- When the request started.
    at                 INTEGER NOT NULL,
    -- 0 relayed for a client; 1 refused before the upstream, which spent
    -- nothing and has no key, model or account to group under; 2 made by the
    -- gateway for itself (store.InternalPath: naming a chat), part of a chat's
    -- cost but no evidence of who was having it; 3 a change a client's own
    -- agent made to it through the MCP server (internal/httpapi/agent): no
    -- request was relayed or refused, and it is in the log to be seen.
    -- Aggregates take kind IN (0, 2), the chat rollups kind = 0. Zero is the
    -- common case, so a caller that does not think about it files a relayed
    -- request.
    kind               INTEGER NOT NULL DEFAULT 0 CHECK (kind IN (0, 1, 2, 3)),
    key_id             TEXT    NOT NULL DEFAULT '',
    account_id         TEXT    NOT NULL DEFAULT '',
    -- Whose account served it: anthropic, openai. Kept with the row because,
    -- like the names, it has to outlive the account. Empty when no account
    -- did (031 filed every earlier relayed row as anthropic, the only one
    -- there was).
    provider           TEXT    NOT NULL DEFAULT '',
    -- The real model that served it: what was spent, and what reports group
    -- by. alias is what the client asked for when that was an alias.
    model              TEXT    NOT NULL DEFAULT '',
    alias              TEXT    NOT NULL DEFAULT '',
    path               TEXT    NOT NULL,
    -- The chat, as the client's own headers name it -- never derived from the
    -- messages, so the gateway groups requests without looking at content.
    -- Measured on the wire 2026-09-17: Claude Code sends
    -- X-Claude-Code-Session-Id, opencode and crush x-session-id, Codex
    -- session_id; internal/api/conversation.go has the table. Empty when the
    -- client sent nothing, never a guess: a fabricated grouping is
    -- indistinguishable from a true one once stored, and the empty bucket is
    -- how an operator finds a client that needs configuring.
    conversation_id    TEXT    NOT NULL DEFAULT '',
    -- The product token from the User-Agent. Stored because it cannot be
    -- recovered: the User-Agent is not kept, and x-session-id alone cannot
    -- tell opencode from crush.
    client             TEXT    NOT NULL DEFAULT '',
    -- How the client was run, where its User-Agent says: for Claude Code the
    -- entrypoint (cli, sdk-cli, sdk-ts...), then /client-app when the Agent
    -- SDK names one (internal/service/clients, Surface). Stored for the reason
    -- client is; it is what tells a headless chat, which Claude Code never
    -- names, from an interactive one not named yet.
    surface            TEXT    NOT NULL DEFAULT '',
    -- A run and the agent within it: an orchestrator's correlation ids for a
    -- fleet of agents that may span machines and keys, so a run's spend can be
    -- summed and gated across the keys that carry it, which neither key nor
    -- conversation_id can (internal/service/limits, Runs). Read off the
    -- inference request -- X-Claudication-Run / -Agent, or a W3C traceparent --
    -- never from the messages, like conversation_id. A run_id is kept only when
    -- it is a live mint (unguessable, so a budget on it cannot be forged) or a
    -- traceparent trace id for grouping; '' when the request carried neither.
    run_id             TEXT    NOT NULL DEFAULT '',
    run_agent          TEXT    NOT NULL DEFAULT '',
    -- Which machine. For a refused request the only identity there is; for a
    -- relayed one, where it ran. Only as true as trusted-proxies makes it.
    ip                 TEXT    NOT NULL DEFAULT '',
    -- 0 is no answer at all.
    status             INTEGER NOT NULL,
    streaming          INTEGER NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    -- The part of output_tokens spent reasoning, where the provider says
    -- (OpenAI does). Inside output_tokens already: shown, never added.
    reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
    duration_ms        INTEGER NOT NULL DEFAULT 0,
    -- To the first event carrying content, stalled-and-retried attempts
    -- included; 0 is not measured. Duration alone cannot tell a long answer
    -- from an upstream that accepted the request and sat on it, which is what
    -- made crush report models "not responding" on 2026-10-01.
    first_token_ms     INTEGER NOT NULL DEFAULT 0,
    -- The failure in one word, decided once when recorded: the upstream's own
    -- type, content_check, no_answer, other. Stored because the text ends in a
    -- request_id, so no two are equal and it can be neither a filter nor a
    -- menu. Empty exactly when the request worked: RecordUsage fills it for
    -- every failure, so `error_code <> ''` is what an error is.
    error_code         TEXT    NOT NULL DEFAULT '',
    -- Empty on success. A stream that failed after its 200 lands here, which
    -- is the only way to tell it from one that worked.
    error              TEXT    NOT NULL DEFAULT ''
);
-- Ascending, not DESC. The rowid rides at the end of every index entry,
-- ascending, so a backwards walk of (at) yields (at DESC, id DESC): the
-- request log's ORDER BY, with no sort. (at DESC) yielded (at DESC, id ASC)
-- and needed a temp B-tree for the last term. Serves every window: reports,
-- budgets, the prune, the unfiltered log.
CREATE INDEX idx_usage_at           ON usage_events (at);
-- A chat's rows: the chat detail, the rollup's per-chat subqueries,
-- ChatContexts, the unattributed bucket (conversation_id = ''). Deliberately
-- not partial: the planner cannot prove a bound ? is non-empty, so a partial
-- index could not serve `conversation_id = ?`, and forgetting the guard once
-- cost 2.6 s per chat list. Full measured 12.1 MB against 10.9 MB partial at
-- 300k rows.
CREATE INDEX idx_usage_conversation ON usage_events (conversation_id, at);
-- The Message filter, and its menu as a covering scan.
CREATE INDEX idx_usage_error_code   ON usage_events (error_code, at);
-- The refused requests, for Forwarded = no: a few per cent of rows, or a flood,
-- and either way only read newest first.
CREATE INDEX idx_usage_rejected     ON usage_events (at) WHERE kind = 1;

------------------------------------------------------------------ copy
-- run_id and run_agent are left to default to '': no request before this
-- carried one.
INSERT INTO usage_events (id, at, kind, key_id, account_id, provider, model, alias, path, conversation_id, client, surface, ip, status, streaming, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, duration_ms, first_token_ms, error_code, error)
SELECT id, at, kind, key_id, account_id, provider, model, alias, path, conversation_id, client, surface, ip, status, streaming, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, duration_ms, first_token_ms, error_code, error
  FROM legacy_usage_events;

------------------------------------------------------------------ drop
DROP TABLE legacy_usage_events;
