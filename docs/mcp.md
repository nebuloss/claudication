# The MCP server (agent tools)

The gateway serves an MCP server at `<public url>/mcp`, on the relay's
listener beside `/v1`: tools the agent inside a client calls about **that
client** — what its names serve, what it may switch them to, its limits and
usage, its chats. It is a client's own agent acting on its own client, behind
its own key, and reaches nothing else: not another client, not an account, not
the gateway's settings.

It speaks the Streamable HTTP transport (MCP 2025-11-25, 2025-06-18 and
2025-03-26: JSON-RPC over POST, answered as plain JSON, no session, `GET` 405)
and takes the client's own key exactly as `/v1` does —
`Authorization: Bearer clc_…` or `x-api-key` — so a missing or wrong key is
401, a switched-off client 403 and a switched-off gateway 404, and its calls
count against the client's rate limit.

How each typed client registers the server in its own configuration files —
under the name `claudication`, each merge owning only that entry so your other
MCP servers stay — is in [clients.md](clients.md#agent-tools-mcp). The protocol
is `go doc ./internal/mcp`, and the tools and their handlers
`go doc ./internal/httpapi/agent`. The clean two-surface design — this
client-scoped server and the separate admin surface — is
[design-mcp.md](design-mcp.md).

## The tools

Every tool's name is `domain_verb`, so the catalogue groups itself. The read
tools are free; each write tool belongs to one **class** the operator grants
([below](#mcp-authorization)).

| Tool | Class | What it does |
|---|---|---|
| `status` | read | The gateway switch, this client's limits and what it used of them, its open requests, its share of each provider's 5-hour and 7-day windows |
| `usage` | read | How full each provider's pooled subscription is in the 5-hour and 7-day windows, when each first resets, and this client's estimated part — in the window, and since a moment it names (`since`). With `used_at` or `spent_at` thresholds (`[80]`, `[5]`), `alerts` says in a sentence each one crossed. Per provider, never per account |
| `model_list` | read | What its names may be bound to now — each model once, with its window, output cap, effort levels, and under `follow` the targets that serve it today — from the same rule as the page's menu |
| `client` | read | Its type, API and mode, each name with its binding and what serves it now (or why nothing can), whether it takes names of its own, and its MCP authorization |
| `chat_list` | read | Its chats of the last week, most recent first: id, title, last activity |
| `agent_list` | read | Its sessions of the last week, most recent first, each with tokens **by model** since a moment (`since`) and its context size — for an orchestrator, its managed agents ([below](#following-a-fleet-of-agents)); the shared per-key budget is reported once |
| `run_usage` | read | A **run**'s spend (`run_open`), summed across every key and machine that carries its token, by agent and by model ([below](#spanning-machines-and-keys)); the whole run for the client that opened it, this key's own part for any other |
| `run_list` | read | The runs this client has open, each with its token, budget, what it spent in the window and what is left, and when it opened — so an orchestrator finds the runs it drives without having kept their tokens |
| `model_bind` | models | Binds one of its names to a model or target `model_list` offers; nothing else is accepted |
| `model_add`, `model_remove` | models | A name of its own for its picker, on a type that takes them; the type's own names stay |
| `model_mode` | models | Switches a custom client between its own names (**binding**) and real model ids (**direct**); a typed client's mode is its type's and this refuses for one |
| `config_update` | config | The client's **Update config** command (`unix` or `windows`), made as the page makes it: once, fifteen minutes, no key in it, for the address the client's machine was set up with. The agent runs it with its own shell |
| `chat_rename` | chats | Sets a chat's title, as an operator's rename does ([below](#chat_rename)); it renames the chat in the gateway, not inside the client |
| `session_budget` | spend | A token budget on **one session** (a chat id), so the gateway refuses that session's requests over it — an orchestrator's ceiling on one agent it manages ([below](#following-a-fleet-of-agents)); `tokens` 0 clears it. Held in memory, cleared on restart |
| `run_open` | spend | Opens a **run** and mints its token — one budgeted group for a fleet that may span machines and keys ([below](#spanning-machines-and-keys)); returns the header to set on each agent. Optional `tokens` budget. Held in memory, cleared on restart |
| `run_budget` | spend | Sets or clears (`tokens` 0) the budget on a run you opened, so the gateway refuses the run's next request on any of its keys over it |
| `run_close` | spend | Forgets a run you opened: it stops grouping and gating new requests; the spend already recorded stays, and `run_usage` still reads it |
| `pref_chat_naming` | prefs | Turns on or off whether the gateway names this client's chats (the title it asks a chat's own model for, under this client's key); matters only for a type whose chats the gateway names |
| `pref_image_fit` | prefs | Turns image-fit on or off: on a Claude request carrying more than 20 images, each over 2000 px is downscaled so Claude does not refuse the request |

The server also carries a short `instructions` block (`go doc
./internal/httpapi/agent`, `const instructions`) that a client may put before
its model: read `client`, `model_list` and `status` first, and `usage` to
watch a task's cost.

## Watching a task's cost

`usage` is how an agent keeps an eye on what a task costs: it notes the time
the task starts and calls `usage` with `since` set to it and the thresholds
it cares about — `{"since": "2026-12-14T09:30:00Z", "spent_at": [5], "used_at":
[80]}` — and is told "This client spent an estimated 5.2% of Claude's 7-day
window since …, past 5%." or "Claude's 5-hour window is 81.0% used, past 80%;
it resets in 1h12m." An MCP server cannot interrupt an agent, so the agent
asks, between steps; to have it do so on its own, say so in the client's
instructions (`CLAUDE.md`, `AGENTS.md`). The figures are the accounts' polled
usage, every few minutes, and the client's part is the estimate its page
shows: its share of the gateway's traffic on each account, so anything else
using the same accounts counts as the gateway's clients.

## Following a fleet of agents

An orchestrator that runs other agents as **separate sessions under one key**
— Claude Code's parallel agents are one case — follows them with `agent_list`.
Each of the key's sessions is one entry: its id and title, when it was last
active, its requests, its context size, and its tokens broken down **by model**
since `since`, so the orchestrator sees which agent on which model is spending.
The one `key` block reports the ceiling they share — this client's single
key's token budget and what the whole fleet has spent of it — because every
session draws on the same key, so stopping one agent frees budget for the
others.

The gateway separates the sessions by the id each request carries, needing no
recording, and the orchestrator maps a session to the agent it launched by that
id. For subscription fullness rather than token counts, use `usage`.

**Budgeting one agent.** `session_budget` (the spend class) puts a token
ceiling on one session by its id. Over it, that session's next request is
refused with the same rate-limit error the key budget gives — a real per-agent
gate, not only a readout, while the key's own budget still bounds the whole
fleet. The window is the key budget's (24 hours), counted the same way (input +
output + cache); `tokens` 0 clears it. The budget shows up beside the session
in `agent_list` with what is left. Budgets are held in memory, so a restart
clears them and the orchestrator sets them again — the key budget, the durable
one, is unaffected. A session with no budget of its own is bounded only by the
key's.

## Spanning machines and keys

`agent_list` and `session_budget` reach only **one key's** sessions. When an
orchestrator summons agents that run on other machines under their own keys, no
key or session links them — so a **run** does. `run_open` (the spend class)
mints an unguessable run token, owned by the client that opened it, with an
optional budget. The orchestrator gives each agent it summons that token as the
header `X-Claudication-Run` — in Claude Code, through
`ANTHROPIC_CUSTOM_HEADERS` in the instance's env or settings, which its own
subagents inherit — plus a distinct `X-Claudication-Agent` label. Every request
carrying the token, under whatever key and from whatever machine, is one run.
`run_list` lists the runs this client has open, so the orchestrator need not
have kept their tokens.

The gateway reads the token off each inference request, records the run and the
agent on the usage row, and strips both headers before the request goes
upstream. `run_usage` then reports the run's spend summed across all its keys,
broken down by agent and by model — the whole run for the client that opened
it, and only its own part for any other key that happens to pass the token.
`run_budget` sets or clears the run's ceiling (over it, the run's next
request on *any* of its keys is refused, the key budget's refusal across the
fleet), and `run_close` ends it; the spend already recorded stays readable.
Runs, like session budgets, are held in memory and cleared on restart.

The token is minted, not chosen, for one reason: a client that holds it can
spend against and be gated by the run, which is how a peer under its own key
joins — so a guessable id would let one client poison or gate another's run.
A request that carries a well-formed **W3C `traceparent`** but no minted token
is grouped by its trace id for `run_usage` (and whatever telemetry already
reads trace context), but never gated: a trace id is not a mint. A request that
carries neither is billed to its key alone. Because propagation is not
transitive, an agent joins a run only if whoever summoned it passed the token
down; a missing token means that agent is on its key, outside the run.

## The server switch

The whole server is switched in **Settings**: off, `/mcp` answers every
client 404 (a JSON-RPC error saying where to turn it on), as a switched-off
gateway does, whatever the client's own switch says; clients keep the server
in their files, so turning it back on needs nothing reinstalled.

## MCP authorization

The read tools always work; every write tool belongs to one **class** the
operator grants on the client's page's **MCP authorization** card, each off
until granted, each its own grant. A grant is a class, not a tool, so the set
of grants stays small as tools multiply:

The label is an action phrase — what granting it lets the agent do — so the
card reads like an Android permission. The class **key** (`models`, `config`,
`chats`, `spend`, `prefs`) is what is stored and never moves, so relabelling is
a display change and a grant outlives it.

| Class (label) | Key | Write tools | What granting it allows |
|---|---|---|---|
| **Change its model names** | `models` | `model_bind`, `model_add`, `model_remove`, `model_mode` | Rebind its names, add and remove names of its own, and switch its naming mode — only to models it is allowed |
| **Update its config files** | `config` | `config_update` | Make its keyless update command |
| **Rename its chats** | `chats` | `chat_rename` | Rename its conversations |
| **Limit its spending** | `spend` | `session_budget`, `run_open`, `run_budget`, `run_close` | Ration its own spend — a session's, a run's |
| **Change its request options** | `prefs` | `pref_chat_naming`, `pref_image_fit` | Toggle its request-shaping options |

Granular on purpose: the model tools change what the client *is*, while the
spend class only *rations* its own spend and never changes what it serves. An
operator who wants a fleet orchestrator grants it **Limit its spending** alone,
without handing over the models or the config. A write tool whose class is not
granted refuses and names it; the read tools, `run_usage` and `run_list`
included, need none.

Model changes only ever reach models the operator allows this client: `model_bind`,
`model_add` and `model_mode` take only what `model_list` offers, and `model_add`'s
no-binding default (the newest Opus) is drawn from that same allowed set — so an
agent can never bind, add or default a name to a model its client is not allowed.

The write tools are listed whether or not their class is granted — a client
keeps its tool list, and this server tells it nothing later — and refuse when it
is not, saying who can grant it. None of them reaches a client's limits, key,
type or enable switch, the accounts, another client or the gateway's settings.
Every call, allowed or refused, is logged at warn level and filed in the
**request log** under the client, path `/mcp/<tool>`, with the name and model it
touched in the model column. A change made is its own kind of row — *Forwarded:
no, a change*, its own entry in that column's filter — and is in no chart, total
or refusal count; a refused one is a refusal like any other (403 when the class
is not granted, 400 otherwise).

`config_update` writes the address the client's machine was set up with: the
one the last install or update command it fetched carried, which the gateway
records at that fetch. It never guesses one from the agent's request, which
behind a TLS proxy or a path prefix can name an address the client cannot
reach, and an update writing that would cut the client off. A client with no
fetch recorded — every one set up before this release — is refused until an
install or update command made on its page has been run once. Its commands
are the agent's own: as many as it asks for, each once and for fifteen
minutes, and none of them replaces the command waiting on the client's page.

A name is the client's, for every chat it has, so the tools say so: to switch
only the chat in hand the agent uses its client's own picker — `/model` in
Claude Code and Codex, `ctrl+l` in crush, `/models` in opencode.

## chat_rename

`chat_rename` (the chats class) stores the title as a manual one, so neither
the gateway's titler nor the client's own naming request (Claude Code, crush
and opencode name their chats) replaces it; it renames the chat in the gateway,
not inside the client. Only a chat with requests from this client's key can be
named. With no `chat_id` it names the chat the call comes from when the client
says which: Codex puts its `sessionId` in each call's `_meta`; Claude Code,
crush and opencode send nothing that ties an MCP call to a chat (measured:
Claude Code 2.1.308 sends its session header on model requests only), so their
agent gives the id, from `chat_list`.

## Verified live

Checked live on 2026-10-22 against a throwaway gateway: Claude Code 2.1.308
(the installed file, its model API a stub) listed the tools then shipping as
`mcp__claudication__*` and called `list_models` through the gateway, and
`claude mcp list` showed it connected, and refused a wrong key with the 401;
crush (v0.97.2) listed them as `mcp_claudication_*` and called the same tool.
`update_config` refused without the **Config** capability, and with it granted
handed back a command that, run, rewrote Claude Code's file keeping its key.
(That run predates the `domain_verb` rename; the tools were then `list_models`
and `update_config`.)
