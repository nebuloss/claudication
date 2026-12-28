# Pointing a client at the gateway

A **client** is one tool on one machine, as the gateway knows it: a type, one
API key, its own model names, its limits and its switches. Make one on the
**Clients** screen of the admin UI; its page then has everything that tool
needs — the key, the address, its files and a one-line install command.

| Type | What the gateway writes | API it speaks | `/v1` on the base URL? |
|---|---|---|---|
| Claude Code | [`claude-code.sh`](../configs/clients/claude-code.sh) | Anthropic Messages | no |
| Codex CLI | [`codex.toml`](../configs/clients/codex.toml) + [`codex-models.json`](../configs/clients/codex-models.json) | OpenAI Responses | yes |
| opencode | [`opencode.jsonc`](../configs/clients/opencode.jsonc) | Anthropic Messages | yes |
| crush | [`crush.json`](../configs/clients/crush.json) | Anthropic Messages | no |
| Antigravity CLI | [`antigravity-cli.sh`](../configs/clients/antigravity-cli.sh) + [`settings.json`](../configs/clients/antigravity-cli.json) | Gemini API | no |
| Claude desktop app | [`claude-desktop.json`](../configs/clients/claude-desktop.json) → the Windows registry | Anthropic Messages | no |
| Custom | nothing: the key, the addresses, its names and a snippet per SDK | any | — |

Each type speaks its own API, fixed by the type: there is no choice to make,
because every API reaches every model (see [client-apis.md](client-apis.md)).
The files in `configs/clients/` are each type's starting point, complete and
commented, with the names a new client of that type is given, and each but the
Claude desktop app registers the gateway's MCP server
([Agent tools](#agent-tools-mcp)). The
gateway writes them for a client with its own names and its own key, and its
page shows them. Each type's table — its model
fields, its default names, its API — is `go doc ./internal/service/clients`,
with the source each was read from.

The last column is what trips everyone up: each tool has its own opinion about
whether the base URL carries `/v1`, and none says so when you get it wrong. You
just get 404s. The client's page gives the right one.

## The key

Keys look like `clc_…`, one per client. A client's page shows its key until the
client is **configured** — the first time its install command is run or its key
is used, refused or not. From then on the page says when, and neither the key
nor the install command is offered again: a key that is in use has nowhere it
still needs to go. To set the client up again, regenerate its key on its page;
the old one stops working at once.

A configured client's files still change: a name added, renamed or rebound to
a model with another window. Its page then offers **Update config**, a
one-line command like the install one — single use, fifteen minutes, its state
shown live — whose files carry **no key**. It rewrites only the model parts of
each file and keeps the key that is on the machine:

| Client | What an update rewrites | What it keeps |
|---|---|---|
| Claude Code | every line of `claude-code.sh`; on Windows every user variable | the `ANTHROPIC_AUTH_TOKEN` line; on Windows that variable |
| Codex CLI | `config.toml`'s gateway keys and tables, and the whole catalog | nothing to keep: neither file holds the key, which is in `CLAUDICATION_API_KEY` |
| opencode | `provider.anthropic.models`, `model`, `small_model` | the provider's `options`, its `apiKey` included |
| crush | `providers.claudication.models`, `models.large`, `models.small` | the rest of the provider, its `api_key` included |

A machine that was never set up with the client — no `claude-code.sh`, no key
line in it, no `crush.json` or `opencode.jsonc` — is refused before anything is
written: *this machine was never set up with this client; regenerate the key
to install it*. The admin API refuses an update whose files contain the key, or
its prefix, so the command is safe on a screen.

From a shell, for a provisioning script:

```sh
claudication clients add -name laptop               # a custom client, real model ids
claudication clients add -name laptop -type crush   # a crush client, with crush's names
```

**One key format, both APIs.** The same `clc_…` works on `/v1/messages` and
`/v1/responses`; only the header differs, and the gateway takes either on
either —

```
Authorization: Bearer clc_…     what Codex and the OpenAI SDKs send
x-api-key: clc_…                what Claude Code and the Anthropic SDKs send
```

— so the one thing to get right is that Codex reads its key from the
*environment variable* named by `env_key`, never from the config file.

## One command instead of files

A typed client's page makes a command that writes its files into place:

    curl -sL <public url>/i/K7M4-QX9P | sh       # Linux and macOS
    irm <public url>/i/K7M4-QX9P | iex           # Windows

Short, to be typed on another machine: the code is eight characters, read in
any case, with or without its dash, and `O` and `0`, `I`, `L` and `1` are the
same. One address serves both shells — PowerShell says so in its User-Agent,
and `?shell=sh` or `?shell=ps1` says it outright for anything else. A refused
command prints why rather than failing silently.

Or remember one line, the same for every client, and type only the code:

    curl -sL <public url>/i | sh                 # asks: the code on the client's page
    irm <public url>/i | iex

`/i` with no code is a script that asks for it on the terminal and then runs
`/i/<code>`, fetched from the public URL if one is set, else from the address
the line was typed with. The page shows both lines and the code.

A command works **once**, for fifteen minutes. The page shows it waiting with
its countdown, then when, from which address and on which platform it was run,
or that it expired; a new one is a click. Running it marks the client
configured.

A tool's own config is merged, not replaced: crush gets its `claudication`
provider and its `large`/`small` picks, opencode its provider and default
models, Codex its model keys and its `[model_providers.claudication]` table,
each the gateway's MCP server under `claudication` and no other entry of its
MCP servers (see [Agent tools (MCP)](#agent-tools-mcp)), and everything else
in the file stays. In Codex's file the gateway's part sits
between `# >>> claudication` markers. JSON on Linux and macOS is merged with
`python3` or `node`; with neither, the gateway's version is put beside the file
as `.claudication`. JSON comments in the existing file do not survive a merge.
Every file it changes is kept beside it as `.bak.<time>`. On Linux and macOS,
Claude Code's file is sourced from `~/.bashrc` and `~/.zshrc`; on Windows its
variables are set for the user.

## Model names

There are no gateway-wide model names. Each client has **slots**: one per model
setting its tool has, each with a name the tool asks for and a binding the
gateway resolves it to.

| Type | Slots, and the name each starts with |
|---|---|
| Claude Code | `large` (`ANTHROPIC_MODEL`), `small` (`ANTHROPIC_SMALL_FAST_MODEL`), `opus`, `sonnet`, `haiku`, `fable` (`ANTHROPIC_DEFAULT_*_MODEL`), `auto` (`CLAUDE_CODE_AUTO_MODE_MODEL`), and any more the operator adds, for `/model` |
| Codex CLI | `large` (`model`), `review` (`review_model`), `agents` (`agents.default_subagent_model`), `small` (`memories.extract_model`, `memories.consolidation_model`), and any more the operator adds, for `/model` and `-m` |
| opencode | `large` (`model`), `small` (`small_model`), and any more the operator adds, for its model list |
| crush | `large` (`models.large`), `small` (`models.small`), and any more the operator adds, for its picker |
| Custom | `large`, and any more the operator adds |

A name is the client's own: two clients can both have a `large`, bound to
different models. It can be renamed on the client's page to anything a config
can carry — lower case, digits, dots and dashes. Names say nothing of a
provider, because a slot can serve either; a Claude Code tier is named for the
tier (`opus` is what `/model opus` asks for), not for the model behind it.

### What a client reads off a name

Some clients switch features on a model's id. None needs the name for it: each
switch has a setting that says the same thing, and the client's files set it.
Each was read from the client and checked against a stub server with the
generated files (the full record is `go doc ./internal/service/clients`):

| Client | Keyed off the id | The setting the files use instead |
|---|---|---|
| Claude Code 2.1.304 | prompt profile, thinking and effort defaults, window — by family substring and full versioned id; `/v1/models` keeps ids with `claude`, but only with `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY`, which is not set | `modelPicker` rows with `behavesAs`, one per name but the classifier's: requests under `large`, `opus`… match those under `claude-large`, `claude-opus`… byte for byte but for the model field |
| opencode 1.17.13 | tool-call streaming off on the Anthropic provider for an id without `claude`; the Anthropic-tuned system prompt for one with it | `"options": {"toolStreaming": true}` on each name, which brings `eager_input_streaming` back on every tool. The prompt has no per-model setting: a plain name gets opencode's generic one |
| crush (fantasy 0.45.1) | summarized thinking asked for only for real Opus, Sonnet and Fable 5 ids, which return empty thinking text otherwise — no name matches, marked or not | `"provider_options": {"thinking_display": "summarized"}` on the provider |
| Codex | nothing: everything it decides about a model is a field of the catalog entry its name keys | the catalog, `codex-models.json` |

Claude Code and opencode names used to carry `claude` for the first two rows.
Clients made then keep their names, which go on working; running the install
command again writes the settings above for them too.

A slot is bound to a **family** — Claude Opus, Sonnet, Haiku or Fable; GPT
Sol, Astra, Luna or Terra — or, where a provider offers every model, to one
**model**. Which version a family serves is the gateway's, set once per family
in **Settings › Models**: **Follow the latest** (the default), each account
serving the newest version of it that it lists and has on — so a plan that
never gets the latest still serves the family, with the version it has, and
accounts with the newest are tried first — or one version for every client,
served by the accounts that have it, an account without it serving no
request for the family. A new client's slots follow families, so it moves to
a new release on its own.

How clients are offered models is also chosen there, per provider:
**Families** (the default) lists each family once — in a name's menu, a
client's Allowed models, a direct-mode client's list (`claude-opus`,
`gpt-sol`) and the MCP server's `list_models`; **Every model** lists each
version and no family. A binding made in the other mode keeps serving, and
its menu shows it as bound now. Where a list or a written config
needs one context window and one output limit for a family, it is the
smallest among the versions that may serve it: a client sized for the newest
would be refused by an account serving an older one with less room.

A typed client may ask for its slot names and nothing else: every model it can
ask for of its own accord has a slot, so a real id typed into its model picker
is refused, naming its slots. That is what makes moving a client one change on
its page and nowhere else.

A **custom** client has two modes, and keeps both settings: in **binding** mode
it names its slots like a typed one; in **direct** mode it names real model ids,
and a Models page on the client says which it may use. Keys from before clients
existed became custom clients in direct mode.

### What reaches what

Both APIs reach both providers: a model of the provider that speaks the
client's API as the request came, one of the other through the gateway's
translation. See [client-apis.md](client-apis.md).

A client is only ever offered what it can be served now: its page's menus,
a direct-mode client's Models page and its `/v1/models` list a model only when
a connected, switched-on account lists it and has it on, and a target only
while it resolves to such a model. A slot whose binding has since become
unavailable keeps it, shown with the reason — no account lists it, or it is
switched off on every account — and leaves the client's model list until it
is rebound to something available.

A client keeps the type it was made with. Its key was issued for that one
client, and its slots are its type's configuration fields, so another type
is another client: make one, with its own key, rather than change one.

A client made before the API became its type's — an opencode or a crush once
pointed at Responses — speaks its type's API from then on, and needs its
install command run again for its files to say so. Its names stay as they
were.

### The files carry the models' facts

crush and Codex do not discover a model's limits, and opencode takes them only
from its config, so a client's files describe each name with the model it
serves now: its context window, output cap and effort levels. They are written
when the page or the install command writes them; after rebinding a slot to a
model with other limits, run the install command again — or, once the client
is set up, its **Update config** command. The gateway writes them, from the
committed files embedded in the binary, for the page, both commands and the
MCP server alike (`go doc ./internal/service/clientconfig`, whose tests check
every rewrite against the committed files).

## Chats

A client's chats are on its page. The gateway groups requests into chats by the
session header its type sends (in `internal/service/clients`), and names them.

Claude Code, crush and opencode name their own sessions, and the gateway reads
that name off the answer: that request is counted in the chat's cost but not
as one of its turns, and nothing more is sent. Since that costs nothing, those
types have no switch and their chats are always named. (Claude Code names only
interactive sessions: `claude -p` sends no naming request, so a headless chat
stays unnamed.)

For Codex and custom clients the gateway asks the chat's own model for a
title itself, under the client's key, on the provider that served the chat,
and not while the client is at a limit — a request on the operator's
subscription, which the client's **Name chats** switch turns off.

## Switches and limits

A client can be switched off from its row or its page: its requests are then
refused `403 this client is disabled`, and recorded as refused. Each has a
request rate and a rolling 24-hour token budget, set on its Usage page beside
the figures they bound, with suggestions from its own last 7 or 30 days and a
preview of what a limit would have refused. Above them all is the **Gateway**
switch in Settings: off, every client request is refused, and `/health` says
`"accepting": false`.

A client that sends many screenshots has one more, on its page: **Shrink
images when a request carries more than 20**. Past 20 images in one request
Claude refuses any over 2000 px on a side, and images from earlier turns
count, so a long conversation starts being refused over a picture already in
its history. Switched on, the gateway caps those images at 2000 px on a
request Claude serves, and touches nothing else. Off by default, being the one
change it makes to what the model is shown; why, and what it costs, is in
[refused-requests.md](refused-requests.md#the-one-rewrite-you-have-to-ask-for).

### Names of your own, for a client's picker

Every typed client can have more names than its settings take: **Add a model**
on its page adds one, bound to any model or target like the others, and the
next file the page writes declares it, so the client's own model picker offers
it for a chat. Such a name can be renamed, rebound and removed; the type's own
names stay, since its settings always name them. Where each one appears:

| Client | Where an added name is declared | How a chat picks it |
|---|---|---|
| Claude Code | a `modelPicker` row with `behavesAs` the model it serves; no variable | `/model <name>`, or the `/model` list |
| Codex CLI | an entry in `claudication-models.json` at its model's window; no key of `config.toml` | `/model`, or `codex -m <name>` |
| opencode | a model on the `anthropic` provider at its model's limits, with `toolStreaming` | the model list (`/models`) |
| crush | an entry of the provider's `models`, named `<name> · <model>` | `ctrl+l`, either tab (below) |

Claude Code takes a `/model <name>` that is a `modelPicker` row at once, and
handles it as the model its `behavesAs` names; a name with no row is first
probed with a one-token request and then run as an unknown model, at a guessed
200k window. Measured on 2.1.308 against a stub; the record is in
`go doc ./internal/service/clients` (ClaudeCode). On a client already set up,
**Update config** (above) puts a new name on each machine without the key.

### crush's picker

crush runs its coder, task and plan agents and its summaries on the **large**
model, and only a session's title and the web-fetch tool's own agent on the
**small** one. `ctrl+l` opens its picker, which lists every model the file
declares, in a Large and a Small tab, by each one's name — so `crush.json`
names each entry for its slot and the model it serves now, `large · Claude
Opus 5.5`.

A name added on a crush client's page is listed beside `large` and `small`:
the way to keep, say, a GPT model and a second Claude one a keystroke away.

The file's `models.large` and `models.small` are only where a first run
starts. crush saves every pick to its data file —
`~/.local/share/crush/crush.json` — which it reads after `~/.config/crush/crush.json`,
and which wins. A pick also saves the `max_tokens` of the moment, and crush
sends it on every request after; when the slot is later rebound to a model
with a smaller output cap, the gateway lowers that budget to the cap of the
model the slot serves now rather than let the upstream refuse it (for every
client naming its slots; `go doc ./internal/relay/passes`).

### When crush compacts

crush summarises a session when the room left in `context_window` falls to
20k tokens (or to 20% of the window, for windows of 200k and under). It counts
the context correctly — input, cache reads and cache writes, as the gateway
passes them through — so the figure in the config is the one that decides.

`crush.json` declares **600k** for the models whose real window is 1M, so crush
compacts at about 580k. Declared at 1M it compacted at 980k, and sessions ran
there: on the request log over four days of crush traffic, the median Opus turn
carried 458k tokens and the largest 981k. Every turn re-reads its whole cached
context, so that is quota and time to first token spent on every turn, and
models do their weakest work at the far end of a long context. 600k keeps most
sessions whole and stops the longest ones well short of the edge.

The number only moves crush's compaction point and its context gauge; nothing
is sent upstream, and the window Anthropic allows stays 1M. Raise or lower it
in your own copy to taste — 800k compacts rarely, 400k often.

## Agent tools (MCP)

The gateway serves an MCP server at `<public url>/mcp`, on the relay's
listener beside `/v1`: tools the agent inside a client calls about **that
client** — what its names serve, what it may switch them to, its limits and
usage, its chats. It speaks the Streamable HTTP transport (MCP 2025-11-25,
2025-06-18 and 2025-03-26: JSON-RPC over POST, answered as plain JSON, no
session, `GET` 405) and takes the client's own key exactly as `/v1` does —
`Authorization: Bearer clc_…` or `x-api-key` — so a missing or wrong key is
401, a switched-off client 403 and a switched-off gateway 404, and its calls
count against the client's rate limit.

| Tool | Tier | What it does |
|---|---|---|
| `status` | read | The gateway switch, this client's limits and what it used of them, its open requests, its share of each provider's 5-hour and 7-day windows |
| `usage` | read | How full each provider's pooled subscription is in the 5-hour and 7-day windows, when each first resets, and this client's estimated part — in the window, and since a moment it names (`since`). With `used_at` or `spent_at` thresholds (`[80]`, `[5]`), `alerts` says in a sentence each one crossed. Per provider, never per account |
| `list_models` | read | What its names may be bound to now — each model once, with its window, output cap, effort levels, and under `follow` the targets that serve it today — from the same rule as the page's menu |
| `client` | read | Its type, API and mode, each name with its binding and what serves it now (or why nothing can), whether it takes names of its own |
| `chats` | read | Its chats of the last week, most recent first: id, title, last activity |
| `name_chat` | read | Sets a chat's title, as an operator's rename does (below) |
| `bind_model` | manage | Binds one of its names to a model or target `list_models` offers; nothing else is accepted |
| `add_model`, `remove_model` | manage | A name of its own for its picker, on a type that takes them; the type's own names stay |
| `update_config` | manage | The client's **Update config** command (`unix` or `windows`), made as the page makes it: once, fifteen minutes, no key in it, for the address the client's machine was set up with. The agent runs it with its own shell |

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

The whole server is switched in **Settings**: off, `/mcp` answers every
client 404 (a JSON-RPC error saying where to turn it on), as a switched-off
gateway does, whatever the client's own switch says; clients keep the server
in their files, so turning it back on needs nothing reinstalled.

The **manage** tools work only while the client's **Agent may manage this
client** switch (its Settings card) is on, and it is off for every client
until the operator turns it on. They are listed either way — a client keeps
its tool list, and this server tells it nothing later — and refuse, saying
who can turn the switch on. Nothing here reaches a client's limits, key, type
or enable switch, the accounts, another client or the gateway's settings.
Every manage call, allowed or refused, is logged at warn level and filed in
the **request log** under the client, path `/mcp/<tool>`, with the name and
model it touched in the model column. A change made is its own kind of row —
*Forwarded: no, a change*, its own entry in that column's filter — and is in
no chart, total or refusal count; a refused one is a refusal like any other
(403 with the switch off, 400 otherwise).

`update_config` writes the address the client's machine was set up with: the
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

`name_chat` stores the title as a manual one, so neither the gateway's titler
nor the client's own naming request (Claude Code, crush and opencode name
their chats) replaces it; it renames the chat in the gateway, not inside the
client. Only a chat with requests from this client's key can be named. With
no `chat_id` it names the chat the call comes from when the client says which:
Codex puts its `sessionId` in each call's `_meta`; Claude Code, crush and
opencode send nothing that ties an MCP call to a chat (measured: Claude Code
2.1.308 sends its session header on model requests only), so their agent gives
the id, from `chats`.

What each typed client's files write — every one under the name
`claudication`, and each merge owning only that entry, so your other MCP
servers stay:

| Client | Where | How the key gets there |
|---|---|---|
| Claude Code | `--mcp-config=` in the `claude` function, beside `--settings`; it adds to your servers, it replaces none | `Authorization: Bearer ${CLAUDICATION_MCP_KEY}`, which the function sets from `ANTHROPIC_AUTH_TOKEN` for that one command — Claude Code never expands `ANTHROPIC_AUTH_TOKEN` toward a remote server, and the `=` keeps the flag, which takes several values, from swallowing a prompt |
| Codex | `[mcp_servers.claudication]` with `url` and `bearer_token_env_var = "CLAUDICATION_API_KEY"`, the variable its provider reads — Codex refuses an inline token for an HTTP server | from the variable |
| crush | `mcp.claudication`: `type: "http"`, `url`, `headers` | the key, as its provider's `api_key` holds it |
| opencode | `mcp.claudication`: `type: "remote"`, `url`, `oauth: false` (or it tries an OAuth sign-in on any refusal), `headers` | the key, as its provider's `apiKey` holds it |

An update writes Claude Code's and Codex's entries again, since they hold no
key; crush's and opencode's hold the key, so an update leaves the MCP servers
of those files as they are on disk. A crush or opencode machine set up before
the MCP server existed gets it by being set up again (regenerate the key).
Claude Code on Windows has no `claude` function, so no MCP server either: add
it with `claude mcp add --transport http claudication <url>/mcp --header
"Authorization: Bearer clc_…"`. A custom client's page gives the address and
the header. Claude Code 2.1.308 caches a 401 or 403 from a server as "needs
authentication" and may skip it on later starts ("cached needs-auth"); after
switching a client back on, reconnect it from `/mcp`.

Checked live on 2026-10-22 against a throwaway gateway: Claude Code 2.1.308
(the installed file, its model API a stub) listed the nine tools as
`mcp__claudication__*` and called `list_models` through the gateway, and
`claude mcp list` showed it connected, and refused a wrong key with the 401;
crush (v0.97.2) listed them as `mcp_claudication_*` and called the same tool.
The manage tier refused `update_config` with the switch off, and with it on
handed back a command that, run, rewrote Claude Code's file keeping its key.

## Antigravity CLI

`agy`, Google's Antigravity CLI, in its API-key mode: the gateway's address in
`GOOGLE_GEMINI_BASE_URL`, the client's key in `GEMINI_API_KEY`, and
`"modelProvider": "gemini"` in `~/.gemini/antigravity-cli/settings.json` —
without that setting agy ignores the key. The install command writes both
files; agy then skips its own sign-in and speaks the Gemini API to the
gateway.

agy offers only the models in its own catalogue, and refuses any other name.
Each choice goes out as a base id, its thinking level in the request — Gemini
3.8 Flash (Low) as `gemini-3.8-flash` with a small thinking budget — and its
side calls as `gemini-3.1-flash-lite-preview`. Those ids are the client's
names, each bound on its page:

| Name | agy's choice | Follows by default |
|---|---|---|
| `gemini-3.1-pro-preview` | Gemini 3.1 Pro, and agy's default | Gemini Pro |
| `gemini-3.8-flash` | Gemini 3.8 Flash, any level | Gemini Flash |
| `gemini-4-argon` | Gemini 4 Argon | Gemini Argon |
| `gemini-3.1-flash-lite-preview` | its side calls | Gemini Flash-Lite |

A name can serve any model — Claude's or GPT's as well as Gemini's. When agy
adds a model to its catalogue, or for its older entries (Gemini 3.7 and 3.6
Flash, sent as `gemini-3.7-flash` and `gemini-3.6-flash`), add the id as a name
of your own; the request log shows the id of anything it was refused. Measured
with agy 1.4.6 (`go doc ./internal/service/clients`, AntigravityCLI).

## gemini-cli

gemini-cli speaks the same Gemini API, pointed at the gateway by the same
two variables — `GOOGLE_GEMINI_BASE_URL` and `GEMINI_API_KEY` — and needs no
settings for it. It names real Gemini ids, its side calls among them, under
names that follow its experiments, so make it a **Custom** client in direct
mode and let it name the models the accounts serve.

## The Claude desktop app

The Claude desktop app can draw its inference from the gateway instead of
signing in to claude.ai, through its own **third-party-inference** provider.
Make a **Claude desktop app** client and run its install command on the
Windows machine (**Windows only** for now): it writes three values as machine
policy under `HKLM\SOFTWARE\Policies\Claude` — the provider (`gateway`), the
base URL, and the key — and the app reads them the next time it starts and
lists the gateway's Claude models in its own model picker.

- The `…\Policies\…` subtree is writable only by an **administrator**, so the
  install command elevates (a UAC prompt). Run it from an **elevated
  PowerShell** and it writes straight through with no prompt — which is what an
  unattended setup wants. It writes `HKLM` (machine policy), not `HKCU`, so the
  values land in the hive the app reads whatever account elevates, and the app
  ignores `HKCU` once `HKLM` is set.
- The base URL must be **HTTPS** (the app refuses a non-loopback `http` URL)
  and carries **no path**: the app appends `/v1/messages` to send and
  `/v1/models` to discover. So it is a plain Anthropic Messages client in
  [direct mode](client-apis.md) — served the real `claude-*` ids, the ones the
  connected accounts serve less any switched off for it on the client's
  **Models** page.
- Enable it in the app first: **Help → Troubleshooting → Enable Developer
  Mode**, then **Developer → Configure Third-Party Inference**; fully quit and
  reopen the app after the install, as it reads its configuration only at
  launch.
- There is **no update command**: the key lives in the registry value, which
  an update could not carry, and the app discovers its models itself. A moved
  gateway is set up again (regenerate the key).

**Without administrator** there is no command: open the app's **Developer →
Configure Third-Party Inference** and enter the three values the client's page
shows — provider `gateway`, the base URL, the key. The app keeps them per user
(its key store is encrypted per account), which is why the gateway cannot
script this route and why copying the app's own `%LOCALAPPDATA%\Claude-3p\`
files into a setup is unsupported. The registry command is the unattended
route; this is the by-hand one.

## Before you run Codex

Two prerequisites that have nothing to do with the gateway. Both look like the
gateway failing, and neither is.

**bubblewrap.** Codex sandboxes every shell command, and without `bwrap` the
first tool call panics:

```
bubblewrap is unavailable: no system bwrap was found on PATH and no bundled
codex-resources/bwrap binary was found next to the Codex executable
```

The model then explains, at length and convincingly, that it cannot run
anything — which reads like a broken tool bridge. Install `bubblewrap` from
your package manager, or drop the one from the Codex release next to the binary
at `codex-resources/bwrap`.

**The model catalog**, which is what `codex-models.json` is. Codex looks its
model up in a catalog compiled into its own binary, and the client's names are
not in it:

```
warning: Model metadata for `large` not found. Defaulting to
fallback metadata; this can degrade performance and cause issues.
```

The fallback is conservative, so a million-token model gets auto-compacted as
though it were far smaller and long sessions shed context early.
`model_context_window` in config.toml does **not** fix it — the lookup is by
name. The gateway writes one entry per slot name, at its model's window.

Codex refuses an entry carrying neither `base_instructions` nor
`model_messages.instructions_template`, so every catalog must contain a system
prompt. The one in `codex-models.json` is a short stand-in, because Codex's own
lives inside its binary. Measured on the same task, that is 10,148 tokens a
turn against 19,346 with Codex's real prompt — cheaper, and less good at
editing. To use the real one:

```sh
scripts/codex-model-catalog.py --codex $(which codex)
```

It clones a real entry per model out of the binary you are running. Re-run it
after upgrading Codex.

## curl, to check the plumbing

With a custom client's key in direct mode, which names real models:

```sh
curl https://claudication.example.com/v1/messages \
  -H "x-api-key: clc_…" \
  -H "anthropic-version: 2023-06-01" \
  -H "content-type: application/json" \
  -d '{"model":"claude-haiku-4-5","max_tokens":64,
       "messages":[{"role":"user","content":"hello"}]}'

curl -N https://claudication.example.com/v1/responses \
  -H "authorization: Bearer clc_…" \
  -H "content-type: application/json" \
  -d '{"model":"claude-opus-5","stream":true,
       "input":[{"type":"message","role":"user",
                 "content":[{"type":"input_text","text":"say hi"}]}]}'
```

With a typed client's key, name one of its slots instead. `/v1/models` lists
what that key may ask for:

```sh
curl https://claudication.example.com/v1/models -H "x-api-key: clc_…"
```

A real Codex request, replayed and judged the way Codex judges it:

```sh
scripts/probe-codex.py --key clc_… --url https://claudication.example.com --roundtrip
```

## Which base URL

The client's page shows it. Two cases:

- **One listener** (`admin-listen` empty) — the address your browser is on is
  also the relay, and the UI uses it.
- **Split listeners** — the browser is on the *admin* address and the relay is
  somewhere else. The gateway cannot learn the hostname clients use, so set
  `public-url` in the config or the UI will say it is guessing.

## From the shell

On the machine running the gateway. Shell access to the state directory is
already the higher privilege, so none of these asks for the admin password.

| Command | What it does |
|---|---|
| `claudication clients add -name NAME [-type TYPE]` | Make a client and print its key, for a provisioning script. |
| `claudication clients list`, `clients delete -id ID` | List clients; delete one and its key. |
| `claudication passwd` | Reset the admin password. The recovery path when it is lost. |
| `claudication login-url` | A single-use link that signs a browser in. Spent on first use. |
| `claudication backup FILE` | A consistent snapshot without stopping the service. Holds the sealing key and every stored token, so it is as sensitive as the state directory. |

## When it does not work

| What you see | What it usually is |
|---|---|
| 404 on every request | The `/v1` question above. Add it or drop it. |
| 404 saying the gateway is switched off | The **Gateway** switch in Settings is off. |
| 403 "this client is disabled" | The client's own switch is off, on its row or its page. |
| 400 "dimensions exceed max allowed size for many-image requests" | More than 20 images in the request and one over 2000 px. Switch on **Shrink images** on the client's page. |
| 400 naming the client's model names | A typed client asked for a name that is none of its slots — usually a model typed into its picker by hand. |
| 401 | The key is wrong, regenerated, or in a header this client does not send. Either header works, on either API. |
| 429 whose message is the single word `Error` | Not a rate limit. The attribution gate — see [refused-requests.md](refused-requests.md). Leave `passthrough.claude-code-attribution` on. |
| "Third-party apps now draw from your extra usage" | Not a billing message. A content check refused the request; bisect it with `scripts/bisect-refusal.py`. |
| Only haiku works, opus and sonnet 429 | Same attribution gate, from the other side. |
| Codex: "stream closed before response.completed" | The gateway sends a terminal event on every path, so this points at something between it and Codex — usually a proxy buffering the stream. |

## A note on what is verified

All four configurations have been run. The opencode, crush and Claude Code ones
are in use on this network; the Codex one was checked by installing Codex CLI
0.154.0 and pointing it at the gateway, which held multi-turn sessions with
real shell tool calls against a live subscription on both Sonnet 5 and Opus 5 —
with the shipped `codex-models.json` and with a cloned one. Fable was checked
directly against both APIs. The per-client names were checked against each
type's tests and the sources cited in `internal/service/clients`.
