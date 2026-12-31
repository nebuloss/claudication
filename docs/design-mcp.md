# MCP server — clean design

Status (2026-12-31): the **Client MCP** surface below is **implemented** —
five classes, `domain_verb` names, the new `model_mode`, `run_list`,
`pref_chat_naming` and `pref_image_fit` tools, and `chat_rename` gated under
Chats; [`mcp.md`](mcp.md) documents it. Still **proposed**: the **Admin MCP**
surface, and the client tools marked *deferred* below (`model_rename`,
`config_show`, `chat_show`, `chat_unname`). Related:
[`design-agent-budgets.md`](design-agent-budgets.md) (the budgets and runs this
builds on).

## Why rework

The MCP server grew a tool at a time. Its authorization was first one "manage"
switch, then two, then four capabilities — grants bolted onto whatever tools
existed, not classes a tool belongs to. This redesigns the surface so a grant
is a *class* of the client (an Android-style permission group), the tools cover
each class precisely, and a second trust tier — administering the gateway — is
a separate surface rather than a bigger grant on a client's key.

## Two surfaces, split by who you are

The deciding fact is **what credential authenticates the call**, because that is
what bounds the blast radius.

| Surface | Endpoint | Auth | Scope |
|---|---|---|---|
| **Client MCP** | `/mcp` on the relay listener | the client's own key | that one client |
| **Admin MCP** | `/admin/mcp` on the admin listener | an admin credential | the whole gateway |

A client's key can only ever touch its own client — bounded spend, no reach
into anything else — which is exactly what makes it safe to hand the key to an
agent running inside the client. Administering the gateway (making clients,
connecting accounts, changing settings) must therefore **not** be a grant on a
client key: that would turn every such key into a master credential, so a
leaked key or an agent with a poisoned context could mint clients and attach
upstream accounts. Admin tools live on the admin listener, behind admin auth,
reachable only where the admin UI is.

---

## Client MCP (`/mcp`, the relay)

Two rules keep it clean:

1. **Reads are free; writes are a grant.** Reading your own client is always
   safe, so every read tool works unconditionally. Every tool that *changes*
   something belongs to exactly one class and needs that class granted.
2. **A grant is a class, never a single tool** — the permission group. The set
   of grants stays small and legible however many tools a class holds.

Grants are rows in `client_grants` keyed by the class (as today, keys stable and
labels display-only; `internal/service/clients` `Capabilities`). The read tools
need none.

### Observe — free, no class

| Tool | What |
|---|---|
| `status` | gateway accepting; this client's rate limit & token budget and what's used; open requests; its granted classes |
| `usage` | each provider's subscription fullness & resets; this client's spend; `used_at`/`spent_at` → `alerts` |
| `client` | overview: name, type, API, mode; each name with its binding, what serves it, why not; its preferences; every class with `granted` true/false — the manifest |

### Classes

**Models** — its names and what they serve
| Tool | R/W | What |
|---|---|---|
| `model_list` | read | bindable targets (models + families) with window, output, effort, images |
| `model_bind` | write | rebind an existing name |
| `model_add` | write | add a name of its own |
| `model_remove` | write | remove an added name |
| `model_rename` | write · deferred | rename one of its added names (needs a renamable-slot guard; a type's own names must stay) |
| `model_mode` | write · shipped | switch naming mode binding↔direct (custom clients) |

**Config** — its on-machine configuration
| Tool | R/W | What |
|---|---|---|
| `config_show` | read · deferred | its current config files / what an update would write |
| `config_update` | write | make the update command for a platform |

**Chats** — its conversations
| Tool | R/W | What |
|---|---|---|
| `chat_list` | read | its chats (id, title, last active, requests, models) |
| `chat_show` | read · deferred (optional) | one chat's thread structure — metadata only, not message bodies (content stays behind operator capture) |
| `chat_rename` | write · shipped | set a chat's title (was `name_chat`, now gated) |
| `chat_unname` | write · deferred (optional) | clear a manual title back to automatic |

**Spend** — its budgets and fleet runs
| Tool | R/W | What |
|---|---|---|
| `agent_list` | read | its sessions by cost, per-model, each session's budget, the shared key budget |
| `run_list` | read · shipped | the runs it has open, with budgets and spend (no remembering tokens) |
| `run_usage` | read | one run's spend across keys, by agent & model |
| `session_budget` | write | set/clear a session's budget |
| `run_open` | write | open a run (optional budget) |
| `run_budget` | write | set/clear a run's budget |
| `run_close` | write | close a run |

**Preferences** — its request-shaping toggles · new class
| Tool | R/W | What |
|---|---|---|
| `pref_chat_naming` | write · shipped | turn gateway chat-naming on/off |
| `pref_image_fit` | write · shipped | turn image-fit (shrink >20 images) on/off |

### Naming and discovery

Tools are `domain_verb`, so `tools/list` reads as a grouped catalogue and a
name states its class and action; `status`/`usage` keep bare names as the free
observers. `tools/list` is the catalogue (standard MCP); each write tool's
description names its class and says it refuses without the grant; `status`
reports the granted classes and `client` lists every class with `granted`, so
an agent sees both what it may do and what it could be granted.

### What stays out

Never, on this surface: the client's limits, its key, its type, its enable
switch, content recording, the upstream accounts, other clients, the gateway's
settings. New tools only deepen the classes above.

---

## Admin MCP (`/admin/mcp`, the admin listener)

The same operations the admin UI performs, exposed as MCP tools — no new power,
an agent-facing door to the admin API, gated by admin auth. Served only on the
admin listener, so it is reachable exactly where the admin UI is and nowhere a
client's traffic lands.

An admin credential is fully trusted (like an admin browser session), so the
admin surface is **not** split into least-privilege classes the way the client
one is; its tools are grouped only for legibility. (A read-only admin token is
a possible later refinement — see open decisions.)

Proposed tools, by group:

- **Clients** — `client_list`, `client_show`, `client_create`, `client_edit`
  (limits, mode, name), `client_grant` (set its MCP authorization), `client_delete`,
  `client_install`/`client_update` (its bundle/command).
- **Accounts** — `account_list`, `account_connect_key` (DeepSeek: a pasted key,
  fully autonomous), `account_connect_oauth` (Claude/ChatGPT/Google: returns the
  consent URL for a human, then `account_connect_poll` finishes — partly a human
  step, see below), `account_test`, `account_refresh`, `account_enable`,
  `account_remove`, `account_models`.
- **Gateway** — `gateway_status` (accounts, pool, usage across all clients),
  `gateway_set` (the Gateway switch, the MCP switch, model checks),
  `models_families` (per-provider: offer families or versions, pin a family).
- **Usage** — `usage_overview`, `requests` (the request log, across clients,
  filtered).

### The OAuth caveat

Connecting a subscription account is an interactive browser consent
(`accounts/oauth/start` → the provider's page → `complete`/`poll`). An agent can
*start* the flow and hand back the URL, and poll for completion, but it cannot
click through the consent itself; so `account_connect_oauth` is a human-in-the-
loop tool. `account_connect_key` (DeepSeek) is fully autonomous.

### Auth — the one real open question

Admin auth today is a session cookie opened by the password or a single-use
sign-in link (`RequireAdmin`). An MCP client authenticates with a bearer token,
so the admin MCP needs an **admin bearer credential**: a minted, revocable admin
token the operator creates on the admin UI, sent as `Authorization: Bearer …`,
carrying full admin rights. It is as sensitive as the admin password and should
be mintable, listable and revocable, and off by default.

---

## What changes from today

- `name_chat` → `chat_rename`, now under the **Chats** grant (was free). Every
  other current tool keeps its behaviour under a `domain_verb` name.
- The four capabilities (`bindings`, `names`, `config`, `budgets`) become five
  classes: **Bindings**+**Names** merge into **Models**; **Config** and
  **Budgets**→**Spend** carry over; **Chats** and **Preferences** are added. A
  data migration maps old grants to new classes (no shim — [[no-backward-compat]]).
- New client tools shipped: `model_mode`, `run_list`, `pref_chat_naming`,
  `pref_image_fit`. Deferred: `model_rename` (needs a renamable-slot guard so a
  type's own names stay), `config_show`, `chat_show`, `chat_unname`.
- New admin surface, listener, auth token, and tools — still to build.

## Open decisions

1. **Admin bearer credential** — mint/list/revoke admin tokens on the admin UI;
   off by default. Shape of the token and its storage.
2. **Optional client tools** — keep or drop `chat_show`, `chat_unname`.
3. **Read-only admin token** — worth a second admin credential kind that can
   call only the admin read tools? Or full-rights only, v1.
4. **Final tool/label names** — `domain_verb` throughout; exact verbs and the
   class labels are a last pass.
