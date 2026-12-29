# Design: agent token budgets and load balancing

**Status: proposal. Nothing here is built yet.** This is a design note, not a
record of how the gateway behaves. It is deliberately not in the operator index
([README.md](README.md)) so it is not mistaken for a feature. Delete it, or
fold the parts that ship into the factual docs, once it is built.

## The goal

Two things an orchestrator agent wants from the gateway:

1. **Budgeted load balancing.** The orchestrator holds a token budget, follows
   the tokens its managed agents are spending as they spend them, and when one
   is over its slice stops it and gives the work to another.
2. **Model adjustment by cost.** Translate a provider's subscription fullness
   into token usage per model, so the orchestrator (or an agent itself) can
   switch a model name to a lighter model and see the pressure ease.

An orchestrator now manages not only **subagents** (same session as the main
thread, told apart by surface) but **peer agents it summons** — separate
sessions, possibly separate keys. That is what makes attribution the hard part.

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

## Constraint 2 — correlating a multi-agent run

To budget "the orchestrator and everything it summoned," the gateway must group
requests into a **run** (the whole tree from one root) and, within it, an
**agent** node (with a parent). Today it can group by key, by `ConversationID`,
and by `Surface` — none of which links a summoned peer to its parent. So the
run needs a correlation id that **originates at the root and propagates to
every agent summoned, directly or transitively.** Three ways to get one:

1. **Shared key + orchestrator-declared run (needs no framework support).**
   Every agent in the run uses the orchestrator's key — so the existing
   per-key budget already bounds the whole run. The orchestrator opens a run
   and registers each agent it summons through a new MCP tool, getting back an
   `agent_id`, and passes that id to the child out of band (in the child's
   prompt or env). Each agent tags its requests with its `agent_id` (a header
   the orchestrator injects into the child's gateway config, or an arg). The
   gateway groups by `(run, agent)`.
   *Works today; the orchestrator carries the bookkeeping.*
2. **Propagated trace header (needs framework support).** A
   `traceparent`-style id set at the root and inherited automatically by every
   summoned agent's HTTP requests; the gateway groups by it and reads the
   parent/child from it. *Cleanest and tree-structured — if the agent stack
   actually propagates a correlation header to summoned agents. Most don't yet.*
3. **A key per agent (coarse).** Each summoned agent gets its own key with its
   own budget; the per-key budget and the share tool then work per agent
   unchanged. *Reuses everything, but there is no single run total without
   summing keys, minting a key per agent is heavy and currently an admin
   action (not an agent power), and it does not express the tree.*

**Recommendation:** start with (1) — shared key, run and agents declared over
MCP, `agent_id` carried in a header the orchestrator injects. It needs nothing
from the agent framework and keeps the orchestrator in control. If the stack
later propagates a native trace header, swap the injection for (2) without
changing the ledger or the gate.

## Proposed read tools

- `run_usage` (or a `run` argument on `usage`): for the run this call belongs
  to, tokens **per agent** since the run began, **per model**, each agent's
  budget and what is left, and the run total against the run budget. A query
  over `UsageEvent` grouped by `(run, agent, model)`; near-real-time.
- Keep per-provider subscription share and DeepSeek cost per model, surfaced
  per agent and per run.

An orchestrator polls `run_usage` between steps and decides. No push needed.

## Proposed budget gate

Per-agent and per-run budgets, registered when the run opens. Over a slice (or
the run total), the agent's **next** request is refused, naming the run, the
agent and the overage — the same refusal as the key budget, filed in the
request log the same way. The orchestrator sees it and reacts.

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
  for the whole client / every chat. Under a shared key (approach 1) the agents
  share slot bindings, so the orchestrator cannot rebind one agent's model
  without moving it for all. Per-agent model choice therefore means **the agent
  picks a lighter model name (slot) on its own calls**, not a global rebind —
  or each agent has its own key with its own bindings (approach 3). This is a
  reason the shared-key choice and the model-adjustment goal pull against each
  other, and worth deciding early.

## A staged plan

1. `run_usage` read tool + run/agent correlation (approach 1): the orchestrator
   can see per-agent, per-model spend live. Low risk, reuses the data.
2. Per-model cost readout, honest about subscription vs DeepSeek.
3. Per-agent / per-run budget gate (extends the key-budget refusal).
4. If wanted: per-model window-cost weighting so the subscription % responds to
   model choice — its own measurement task.

## Open questions for the owner

- **Does your orchestration stack propagate any correlation id** (a trace/run
  header) to summoned peer agents? If yes, approach 2 is cleaner; if no,
  approach 1 is the only one that works without framework changes.
- **Do summoned agents share the orchestrator's key, or get their own?** This
  decides approach 1 vs 3, and whether per-agent model switching is a slot
  choice or a per-key binding.
- **How fine does "live" need to be?** Poll-between-steps (seconds to a step)
  is all MCP allows; is that enough, or is there an out-of-band channel in your
  stack that could carry a push?
- **Run and agent budgets in tokens, or in subscription-window share?** Tokens
  are exact and immediate; share is estimated and polled every few minutes.
