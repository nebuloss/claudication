# Design: agent token budgets and load balancing

**Status: stages 1, 2 and 5 have shipped** — the `agents` read tool and the
per-session gate (`set_session_budget`), the same-machine per-session,
per-model readout and ceiling ([mcp.md](mcp.md#following-a-fleet-of-agents));
and the cross-machine run id — `open_run` / `set_run_budget` / `close_run` /
`run_usage`, a minted token (or a W3C `traceparent`) read off each inference
request, recorded per usage row, summed and gated across the keys that carry it
([mcp.md](mcp.md#spanning-machines-and-keys)). What is left is the per-model
cost reading honest about subscription vs DeepSeek (step 2), the finer
within-session subagent split (step 4, capture-based, only if agents nest Task
subagents), and the subscription-window cost weighting (step 6) — all optional.
This is a design note, not a record of how the gateway behaves; it is
deliberately not in the operator index ([README.md](README.md)) so it is not
mistaken for a built feature. Fold each part into the factual docs as it ships,
and delete this once it is all built.

## The goal

Two things an orchestrator agent wants from the gateway:

1. **Budgeted load balancing.** The orchestrator holds a token budget, follows
   the tokens its managed agents are spending as they spend them, and when one
   is over its slice stops it and gives the work to another.
2. **Model adjustment by cost.** Translate a provider's subscription fullness
   into token usage per model, so the orchestrator (or an agent itself) can
   switch a model name to a lighter model and see the pressure ease.

An orchestrator manages a **fleet of agents it summons** — on `dev-agent`
today, separate Claude Code sessions under one key on one box; sometimes peers
on other machines with their own keys. Attribution across that fleet is the
work: same key and box is easy, since the gateway already separates sessions;
separate keys and boxes are the hard part.

## What the gateway already has

- Every request is a `UsageEvent` (`internal/store/usage.go`): model, the slot
  name asked for (`VirtualModel`), provider, `ConversationID` (the chat), the
  `Surface` (Claude Code's entrypoint vs the Agent SDK's sub-app — a subagent
  is distinguishable from the main thread), the key, and every token kind
  (input, output, cache read/write, reasoning). Rows land as each request
  finishes, so this is near-real-time.
- Aggregation: per model (`usagereport.go` `ByModel`), per slot/account
  (`slotusage.go`), per-key subscription-window share estimated from traffic
  (`admin/keyshare.go`), per-key token sum over a range (`keyhistory.go`).
- Enforcement: a **per-key token budget**, a rolling 24 h window
  (`gateway/budget.go`). Over budget, the next request is refused with a
  retry-after. This is the enforcement primitive the design reuses.
- The MCP tools ([mcp.md](mcp.md)): `status`, `usage`, `list_models`,
  `client`, `chats`, `bind_model`. `usage` already reports subscription
  fullness and this client's estimated spend, per provider.

## Constraint 1 — the gateway cannot interrupt a running agent

MCP is pull-only and the gateway is a proxy: it answers requests and watches
bytes go by; it cannot reach into a running agent, and it cannot summon one.
So "interrupt and summon other" is really:

> the gateway **refuses an over-budget agent's next request**, and the
> **orchestrator reacts** — it polls the usage readout between steps, sees the
> refusal or the numbers, and stops / reassigns / summons.

The gateway is the **ledger and the gate**; the orchestrator is the
**scheduler**. Summoning agents stays in the orchestrator's framework.

## Build this first: same machine, one key

Settled by the `dev-agent` inspection (2026-12-29): the orchestrator does
**not** run its managed agents as in-session Task subagents — it runs a **fleet
of separate Claude Code sessions** under one key (55 session transcripts in six
hours, each its own id, launched and listed with `claude agents`). Two
consequences, both good:

- **The orchestrator stays active while they run**, so it genuinely can poll
  the gateway between its own steps and follow them live. A blocking Task
  subagent would suspend the orchestrator until it returned — it could not
  follow that.
- **Each managed agent is a session** — its own `X-Claude-Code-Session-Id`,
  which Claude Code sends on every model request and the gateway stores as
  `ConversationID`. So the gateway separates the agents **with no capture**,
  and the orchestrator, which knows the session ids it launched (and their
  titles — Claude Code names its chats), maps a gateway session to its own
  agent **by id**, directly. No fingerprint, no recording.

So the unit is the **session = the agent**, and the key is the whole fleet.

**The read tool.** For the calling client's key, each active session (agent):
tokens since a moment (`since`) by kind (input / output / cache / reasoning)
and **by model**, its context size (`store.ContextOf`), last activity, and
whether it has a request open now; plus the key total and the key's limits and
token budget (what `status` returns). A query over `UsageEvent` grouped by
`(ConversationID, Model)` for the key — the `chats` tool already groups by
session, so this is `chats` with usage summed per session. Near-real-time; the
orchestrator polls between steps. Call it `agents` (or a `by_session` mode of
`usage`), taking an optional `since` and an optional `chat_id` to ask about
one.

**A per-agent gate is possible here.** Because a session is distinguishable
from the header alone (no capture), the gateway can enforce a **per-session
budget**: over its slice, the next request carrying that `ConversationID` is
refused — the same refusal as the key budget (`gateway/budget.go`), scoped to
one agent. Real per-agent enforcement, not only advice; the per-key budget
stays the fleet ceiling, and the orchestrator can also stop a session itself
with `claude agents`. Budgets registered by the orchestrator over MCP, keyed by
session id.

**Model cost, woven in (part 2).** Each agent's per-model tokens carry the cost
reading beside them: for DeepSeek the exact spend, for a subscription the
estimated window share (`keyshare.go`), each labelled for what it is — so the
orchestrator sees *which agent on which model* is eating the 7-day window, and
tells that agent to pick a lighter name or gates it.

**Budget unit.** For a per-agent or per-key ceiling, **tokens** (exact,
immediate, already what `gateway/budget.go` counts) read best; show the window
share beside them as the "don't exhaust the plan" signal. A ceiling in share
alone would lag — polled every few minutes — and estimate.

**The loop.** The orchestrator polls `agents` between its own steps, sees an
agent past its intended slice of tokens or of the window, and stops or
reassigns it — through `claude agents`, or by letting the per-session gate
refuse it. The gateway informs and can enforce; the orchestrator decides.

### The finer level (optional, needs capture)

If a managed agent *itself* launches in-session Task subagents, splitting those
apart **within** its session is the harder case. Claude Code puts them under
the one session id and marks each only with `cc_is_subagent` in a header that
is not stored, so telling them apart needs the chats-page thread logic —
`besideMain` → `groupThreads` → `readTurn` — run over **captured** content
(in-memory capture is enough; `besideMain` skips any event without a
recording). Threads are named by order (`subagent 1`, `subagent 2`), so mapping
one to a role needs a **first-message fingerprint** the orchestrator matches to
what it dispatched. Build this only if the fleet's agents nest subagents and
the per-session view is not fine enough.

The arch note, if it is built: lift `groupThreads` / `readTurn` / `turnCount`
out of the `admin` package into a shared lower layer (beside `store.ContextOf`,
which is already low enough) so the chats page and this tool share one splitter
— `admin` and `agent` do not import each other (`go doc ./internal/arch`), and
the root hands the agent a capture reader as it already hands one to admin.

## Spanning machines and keys — shipped

Built as described below; the record of how it behaves is
[mcp.md](mcp.md#spanning-machines-and-keys), and this section is the reasoning
behind it. It matters because the orchestrator sometimes summons peer agents on
other machines with their own keys, and correlating *those* into one run is the
problem neither the key nor the session can solve.

To budget "the orchestrator and everything it summoned," the gateway must group
requests into a **run** (the whole tree from one root) and, within it, an
**agent** node. Today it can group by key, by `ConversationID`, and by
`Surface` — none of which links a summoned peer to its parent, and a peer may
run **on another machine under another key**, so neither key nor session is
shared. The run needs a correlation id that rides on the requests the gateway
actually sees.

**The gateway sees only the inference requests, not the agent-to-agent
messages.** So whatever id correlates a run has to end up in a **header on the
LLM request** (Anthropic / OpenAI / Gemini). That is the one seam the gateway
can read.

### How agents correlate today (researched 2026-12-29)

- **No id propagates reliably across a tree of agents yet.** A2A's `contextId`
  groups tasks and messages into one session, but it is **server-generated per
  hop** — a multi-broker A2A network has each broker mint its own, so it is not
  preserved end to end — and an IETF context-management draft states plainly
  that **propagation is not transitive by default** and correlation is easily
  lost across hops.
- **W3C Trace Context (`traceparent`) is the real standard for this.** Its
  `trace-id` is meant to cross every service boundary unchanged, including the
  call into the model provider, with the `parent-id` (span) giving the tree
  edge — but HTTP clients have to forward it on every hop, async / broker hops
  drop it unless re-injected, and agent frameworks do not yet reliably carry it
  into LLM calls.
- **Gateways already do exactly the header trick.** Bifrost, an LLM gateway,
  maps A2A `contextId` to an `x-bf-session-id` header and `taskId` to an
  `x-bf-agent-correlation-id` header on the agent's downstream LLM and MCP
  calls, for observability. The same move gives claudication its run id.
- **Trust the id as a label, not an authority.** Agent-context specs
  (Amplitude's, the IETF draft) warn that a correlation id from an untrusted
  sender must not be believed blindly. A request is still authenticated by its
  key; the run id only *groups*. For a run **budget** to be enforceable it must
  not be guessable or forgeable by another client — so the run id is minted,
  not freely chosen (below).

### The approach

The run id lives in a **request header** the gateway reads off every inference
call, so it works across machines and keys with no shared session:

1. The orchestrator **opens a run** over MCP and gets back an unguessable
   `run` token, with a budget for it. Minted, so one client cannot spend
   against or read another's run.
2. For each agent it summons — a local subagent, or a peer on another box with
   its own key — it passes the `run` token and a per-agent label, and arranges
   for that agent's gateway requests to carry them as headers
   (`X-Claudication-Run`, `X-Claudication-Agent`). "Arranges" is the
   orchestrator's job: inject them into the child's gateway config or env, the
   same seam the install command already uses to seed a child's key.
3. The gateway records the run and agent on each `UsageEvent` (a new column or
   two), independent of key and session, and groups `run_usage` and the budget
   gate by them.

Also **accept a W3C `traceparent`** when one is present: read its `trace-id` as
the run and `parent-id` as the agent edge. Then a stack that already propagates
OpenTelemetry trace context is correlated for free, and one that does not uses
the minted `run` token. Either way the id is a header on the inference request
— the Bifrost pattern — tied to a mint when a budget must be enforced.

Keys need not be shared. A per-agent key keeps its own model bindings and its
own per-key budget, and the run budget sums across the keys and machines that
carry the run id — which is the cross-machine, cross-key case your orchestrator
already creates. The IETF's warning stands: because propagation is not
transitive, a grandchild agent only joins the run if its parent passed the id
on; the orchestrator (or the trace layer) has to carry it down every hop, and a
missing id just means that agent is billed to its key but not to the run.

## In this stack (Claude Code on dev-agent)

Inspected 2026-12-29. Every agent here is **Claude Code 2.1.358** pointed at
the gateway (`ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN` from
`~/.config/claudication/claude-code.sh`). The managed agents are **separate
Claude Code sessions** under one key on one box — handled per session in
[*Build this first*](#build-this-first-same-machine-one-key); in-session Task
subagents, when an agent spawns them, **inherit that environment**. A
cross-machine agent is a separate instance on another box with its own key (its
own claudication client). Nothing emits a correlation id today. To carry a run
id *across instances* — the cross-machine case — Claude Code gives two
supported ways:

- **A minted run id as a custom header (primary).** `ANTHROPIC_CUSTOM_HEADERS`
  (Claude Code ≥ 2.1.227; `Name: Value`, newline-separated) is sent on every
  model request and inherited by subagents. Set it per instance — in its
  settings `env` block or exported before launch, the same seam that already
  sets its key — to `X-Claudication-Run: <token>` plus a per-instance
  `X-Claudication-Agent` label. The **same** run token in each instance's env
  groups them into one run across keys and boxes. Needs no telemetry stack.
- **A real `traceparent` (free, if telemetry is on).**
  `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1` (with `CLAUDE_CODE_ENABLE_TELEMETRY=1`,
  `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`, an `OTEL_TRACES_EXPORTER`) makes
  Claude Code send a W3C `traceparent` to a custom proxy, over the conversation
  and its subagents' requests, each request carrying its own span. The gateway
  reads it when present. Its trace-id groups one instance's run; grouping
  across instances still needs a shared root — the same reason the minted token
  exists.

One limit the inspection settled, and one thing it does **not** limit:

- **No distinct header per concurrent in-session subagent.** If an agent spawns
  Task subagents, they share the instance's env and Claude Code has no
  per-subagent header or env override (confirmed against the sub-agents and
  agent-view docs). So a custom header identifies the **session / instance**,
  not a subagent inside it — telling those apart is the capture-based finer
  level above. `CLAUDE_CODE_GATEWAY_HINT_HEADERS=1` (≥ 2.1.273) adds
  `x-claude-code-request-class` / `-compaction` hint headers worth capturing to
  see whether they separate subagent traffic.
- **Separate sessions need no header at all.** The gateway already tells them
  apart by `ConversationID`, which is why the same-machine fleet is followable
  and gateable **per agent** (*Build this first*), and why the run id is needed
  only to join *different keys / boxes* into one total — the one thing the
  orchestrator cannot otherwise see.

## Proposed read tools

The same-machine tool is in [*Build this first*](#build-this-first-same-machine-one-key)
— the `agents` tool, per session (agent) and per model across the key. The
cross-machine generalisation, once a run id spans instances:

- `run_usage` — *shipped*: for a run named by its token, tokens **per agent**
  (the `X-Claudication-Agent` label) **per model** since a moment, and the run
  total against its budget with what is left. A query over `UsageEvent` grouped
  by `(run_agent, model)` (`store.RunAgentModels`); near-real-time. The whole
  run for the client that opened it, this key's own part for any other — a run
  spans keys, and another key's traffic is not the caller's to read.
- Keep per-provider subscription share and DeepSeek cost per model, surfaced
  per agent and per run.

An orchestrator polls between steps and decides. No push needed.

## Proposed budget gate

Same machine, one key — *shipped*: a **per-session** budget keyed by
`ConversationID` (`set_session_budget`), plus the existing per-key budget as
the fleet ceiling — over its slice an agent's next request is refused by
session, the per-key refusal bites for the fleet (*Build this first*). Across machines —
*shipped*: a per-run budget is registered when the run opens (`open_run`) or
changed later (`set_run_budget`), and over the run total the next request on any
of its keys is refused, the same rate-limit refusal as the key budget, filed in
the request log the same way (`gateway/budget.go` `withinRunBudget`). The
orchestrator sees it and reacts.

## Part 2 inside this frame — model cost

- Per-model tokens per agent is already in the data; surface it so an agent or
  the orchestrator can see which names on which model are eating a window.
- **Subscriptions are not billed per token.** They are rolling 5 h / 7 d
  windows with opaque absolute limits, and the share estimator weights cache
  vs fresh tokens but **not** model (`usage.go`). So on a subscription,
  switching Opus → Haiku does not linearly "save %"; fewer/cached tokens and
  spreading across accounts move the window more than model choice does. To
  make the **percentage itself** respond to model choice, the estimator needs a
  per-model window-cost weight — a measured-or-assumed number per model, and a
  real behavioural change to weigh.
- **DeepSeek is the exact case** — token-billed, real balance
  (`internal/provider/deepseek`). There, cost per model per token is exact and
  model-switching changes spend linearly. A cost readout must say which it is
  showing: DeepSeek money, or subscription window share.
- **Per-agent model switching is not `bind_model`.** `bind_model` moves a name
  for the whole client / every chat, so two agents on the same key share its
  bindings and cannot be switched apart. With a key per agent — the
  cross-machine case — each has its own bindings, so the orchestrator can steer
  one agent to a lighter model without touching the others. Where agents do
  share a key, per-agent model choice instead means **the agent picks a lighter
  model name (slot) on its own calls**. So "switch the heavy agent down" is
  either a per-key rebind or the agent's own slot choice — never a single
  global rebind.

## A staged plan

1. **Same machine, one key** — *shipped*: the `agents` read tool — per session
   (agent), tokens by model since a moment, context, plus the shared key total
   and budget. A `(ConversationID, Model)` query (`store.KeyChatModels`); **no
   capture**. Reuses `chats` grouping and the usage rows
   ([mcp.md](mcp.md#following-a-fleet-of-agents)).
2. Per-model cost beside each agent, honest about subscription vs DeepSeek.
3. A per-session budget gate keyed by `ConversationID` — *shipped*:
   `set_session_budget` registers an in-memory ceiling, and the gateway refuses
   an over-budget session's next request, the key budget's refusal per session
   (`gateway/budget.go` `withinSessionBudget`, `limits.SessionBudgets`).
4. If needed, the finer within-session subagent split (capture + the lifted
   thread logic), only for agents that nest Task subagents.
5. **Spanning machines** — *shipped*: a minted run id carried as a header
   (`ANTHROPIC_CUSTOM_HEADERS`) or a `traceparent`, recorded per usage row
   (`run_id`, `run_agent`), so separate keys / boxes join one run, with a
   per-run gate across them (`limits.Runs`, `gateway/budget.go`
   `withinRunBudget`; `open_run` / `set_run_budget` / `close_run` / `run_usage`;
   [mcp.md](mcp.md#spanning-machines-and-keys)).
6. If wanted: per-model window-cost weighting so the subscription % responds to
   model choice — its own measurement task.

## Settled by the dev-agent inspection (2026-12-29)

- **The orchestrator runs a fleet of separate Claude Code sessions under one
  key** — not in-session Task subagents — and stays active supervising them
  (`claude agents`; 55 sessions in six hours). So each agent is a session the
  gateway already separates by `ConversationID`, **with no capture**, and the
  orchestrator can follow *and* gate them live. The key is the fleet boundary.
- **Nothing emits a correlation id by default**, but Claude Code can send a
  `traceparent` (`CLAUDE_CODE_PROPAGATE_TRACEPARENT=1`) or carry a minted id in
  `ANTHROPIC_CUSTOM_HEADERS` — both needed only for the later cross-machine
  case.
- **Capture is needed only for the finer within-session subagent split**, not
  for following the fleet of sessions.

Left for the owner to decide, when we build:

- **Budget unit — tokens or subscription-window share?** Tokens are exact and
  immediate; share is estimated and polled every few minutes. (Lean: tokens for
  the per-agent / per-key ceiling, share shown beside it.)
- **A gateway-side per-session gate now, or read-only first?** The readout
  alone already lets the orchestrator stop an agent via `claude agents`; the
  gateway gate is a stronger, separate step.
