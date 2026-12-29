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
  for the whole client / every chat, so two agents on the same key share its
  bindings and cannot be switched apart. With a key per agent — the
  cross-machine case — each has its own bindings, so the orchestrator can steer
  one agent to a lighter model without touching the others. Where agents do
  share a key, per-agent model choice instead means **the agent picks a lighter
  model name (slot) on its own calls**. So "switch the heavy agent down" is
  either a per-key rebind or the agent's own slot choice — never a single
  global rebind.

## A staged plan

1. `run_usage` read tool + the run header and the minted `run` token (reading a
   `traceparent` when present): the orchestrator sees per-agent, per-model
   spend live, across machines and keys. Reuses the usage data.
2. Per-model cost readout, honest about subscription vs DeepSeek.
3. Per-agent / per-run budget gate (extends the key-budget refusal).
4. If wanted: per-model window-cost weighting so the subscription % responds to
   model choice — its own measurement task.

## Open questions for the owner

- **Does your orchestration stack emit a W3C `traceparent`** (or any
  correlation header) on the agents' LLM calls? If it does, the gateway reads
  it for free; if not, the orchestrator mints and propagates the `run` token.
  Worth finding out first — it decides whether the minted token is the only
  path or a fallback.
- **Can the orchestrator inject headers into a summoned agent's gateway config**
  on another machine — does your summon step already seed the child's key/env,
  so it could add the run id the same way? If not, how does a peer agent learn
  the run id.
- **How fine does "live" need to be?** Poll-between-steps (seconds to a step)
  is all MCP allows; is that enough, or is there an out-of-band channel in your
  stack that could carry a push?
- **Run and agent budgets in tokens, or in subscription-window share?** Tokens
  are exact and immediate; share is estimated and polled every few minutes.
