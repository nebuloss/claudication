# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Working on claudication

A gateway that proxies Claude, ChatGPT and Google subscription accounts over
OAuth, and DeepSeek API keys, with an embedded admin UI. Go, no CGO; the UI is built into the binary
with `go:embed`.

It serves three client-facing APIs — Anthropic Messages, OpenAI Responses,
which is what Codex CLI speaks, and the Gemini API, which gemini-cli speaks —
and has four upstreams: Anthropic, ChatGPT's Codex backend, Google's
Code Assist, reached as Antigravity — the one place the gateway claims
another client's identity, because Google serves personal accounts to
nothing else (`go doc ./internal/provider/google`) — and DeepSeek's
Anthropic-compatible endpoint, paid by the token from a pasted key and
reached as Claude is (`go doc ./internal/provider/deepseek`). One Gateway switch in Settings turns client traffic
on and off at runtime; each client and each account has its own switch too.

A client is a top-level thing — a type (Claude Code, Codex, opencode, crush,
custom), one API key, its own model names ("slots"), limits and switches;
`go doc ./internal/service/clients` holds each type's spec with the sources it
was read from. There are no gateway-wide aliases: a request's model is one of
its client's names, bound to a model or to a family (claude:opus,
openai:sol), or — for a custom client in direct mode — a real model id or a
family's (claude-opus). It then goes to the provider whose accounts serve that
model (`go doc ./internal/service/models`, route.go); a family is resolved
per account at request time, each account serving the newest version of it
that it has, or the one version Settings › Models set the family to
(family.go, pool.Versions, relay.Rebind); Settings › Models also chooses per
provider whether clients are offered families or every version. Responses reaches ChatGPT as it
came and Claude translated; Messages reaches Claude and DeepSeek as it came and ChatGPT
and Gemini translated (`go doc ./internal/api/anthropic`); the Gemini API
reaches Gemini rewrapped and Claude translated (`go doc ./internal/api/gemini`).
A pair with no translation of its own goes through Messages (`api.Chain`).
Every model is reachable from every API.

## Where code goes

`go doc ./internal/arch` is the map: every package on a layer, importing only
from layers below, and the few rules layering alone does not say. Its test
fails the build when an import crosses a layer or a new package is not on the
map, so place a new package there when you add it.

The HTTP surface is `internal/httpapi`, which only puts things together, with
one package per surface below it: `httpx` (shared plumbing), `gateway` (the
client-facing APIs), `admin` (the admin API), `web` (the embedded UI, and
the welcome page at the root of a relay-only listener) and `agent` (the MCP
server at `/mcp` on the relay: a client's own agent's tools about its client,
behind its key, the manage tools only while its "Agent may manage this
client" switch is on; [`docs/mcp.md`](docs/mcp.md) for the tools,
`go doc ./internal/httpapi/agent` for the handlers, the wire in
`internal/mcp`). They do not import one another; the root hands across what
one needs from another — the gateway's key check in front of `/mcp`, for one.

What a screen shows reaches it through `internal/live`: every write and every
change to state a screen shows marks a topic, and a tab's one event stream
tells its panels to read again ([`docs/data-architecture.md`](docs/data-architecture.md)).
A new write marks its topic, or `TestEveryWriteMarksATopic` fails.

An operator can record a client's content (`go doc
./internal/service/capture`): every leg of each request, bytes as they
passed, held in memory and — with `capture.retention-days` — kept on disk in
a file of its own (`internal/store/recordings`), cut by content so a resent
conversation is stored once, sealed, never in a backup. A recording is known
by its request log row. The relay sees it only as a `relay.Tap` on the
request's context, which watches and never changes a byte. A chat is read as
threads — the requests resending the same first message, a subagent beside
the main thread under one session id — in `internal/httpapi/admin/chats.go`.

A typed client's files are written by the gateway alone
(`internal/service/clientconfig`, from `configs/clients/*`, embedded by the
`configs` package): the admin page shows what it returns, and the install and
update commands and the MCP server's `update_config` carry it.

## Read these before changing the relay

1. `go doc ./internal/relay/passes` — the rule the relay follows, its seven
   exceptions, and why each exists; `passes.OpenAI` is the ChatGPT wire's
   pipeline, which runs one of them. `go doc ./internal/relay` is the relay
   itself: accounts, retries, streaming, the stall retry. There is one relay
   per provider. `go doc ./internal/provider` is the line between the relay
   and the upstreams — `Wire` for the relay, `Accounts` for the pool, the
   poller and the admin API — and `internal/provider/anthropic`,
   `internal/provider/openai`, `internal/provider/google` and
   `internal/provider/deepseek` the only places each one's URLs, headers,
   event names and error shapes appear; `internal/provider/messages` is the
   Messages stream reader the two Messages upstreams share. `go doc
   ./internal/provider/openai` and `./internal/provider/google` are the
   measurement records for the ChatGPT backend and for Code Assist.
2. [`docs/`](docs/) — `refused-requests.md` first: every refusal with the
   measurements behind it. Then `upstream-request-pipeline.md` for what the
   official client sends, and `reversing.md` for how to check any of it.

## Read these before adding or changing a client-facing API

1. `go doc ./internal/api` — what a dialect has to provide, and what it gets
   for free. Anthropic is an implementation of that interface rather than a
   special case, which is what keeps the relay free of per-client branches.
2. `go doc ./internal/api/openai` — the complete record of what Codex sends,
   what it does with the answer, and the measurement behind each mapping
   decision. Kept in the code so nobody has to reverse Codex twice.
3. [`docs/client-apis.md`](docs/client-apis.md) — the operator's view: the
   surfaces, the Gateway switch, and how to add another.
4. [`configs/clients/`](configs/clients/) — a complete, commented config file
   per client, and the one copy of each: the binary embeds them (package
   `configs`) and `internal/service/clientconfig` writes each client's from
   them, and [`docs/clients.md`](docs/clients.md)
   links to them rather than repeating them. Change a stanza there, nowhere
   else.
5. `scripts/probe-codex.py` replays a real Codex request against a live gateway
   and judges the answer the way Codex does. `scripts/probe-chatgpt.py` and
   `scripts/probe-antigravity.py` measure the ChatGPT and Antigravity
   backends directly, without the gateway; both sign in on their own and are
   run by hand.

One package per surface under `internal/api/`, with its own translation beside
it. A dialect's mapping is only defensible next to the evidence for it, and the
evidence is per dialect.

The relay's rule is that the caller's bytes go upstream unchanged. There are
seven exceptions, each named in `internal/relay/passes`, each because the
request cannot otherwise succeed — six repairs in the default pipeline, and the
model-role rewrite the gateway applies when a request names one. Do not add
an eighth on a hunch — see below.

## When a request fails for no visible reason

Anthropic's subscription backend refuses some requests on their *content* and
answers with a message about billing that names nothing:

    Third-party apps now draw from your extra usage, not your plan limits.

Three triggers have been found. All three were found by bisecting a captured
request body; none was found by reasoning about it. `scripts/bisect-refusal.py`
does that automatically — point it at a captured body and a live key and it
narrows to the smallest failing part in a dozen requests.

The gateway labels this refusal in the request log (`ClassifyRefusal`), because
it costs hours every time someone meets it fresh.

## Commands

    make check        # fmt-check, vet, test, test-sh, typecheck, test-web, web build — what CI runs
    make build        # binary at dist/claudication, UI embedded
    make test         # Go tests only, with -race (needs cgo)
    make test-norace  # the same without cgo, for musl or scratch toolchains
    make test-web     # the chart scales and the UI's pure modules, under node
    make test-sh      # sh -n on install.sh and deploy.sh, then install.sh's update logic against stubs
    make typecheck    # tsc over web/ — vite strips types without checking them
    make repro        # build twice and prove the bytes match; CI runs it too
    make unit         # regenerate deploy/claudication.service from install.sh — never edit it by hand

The editing machine has no C compiler, so `-race` (and with it `make test`
and `make check`) cannot run there; only `make test-norace`, `make typecheck`
and `make test-web` can. `scripts/remote.sh` mirrors the working tree,
uncommitted changes included, to the build machine and runs `make check`
there; `scripts/remote.sh make repro` runs any other command in that copy.

One Go test: `go test ./internal/relay/passes -run TestName -race -count=1`
(drop `-race` on the editing machine).

The Makefile pins `GOTOOLCHAIN` to the `go` directive in `go.mod`, so a plain
`go` command may resolve a different compiler than `make` does. CI also fails
on `go mod tidy -diff`.

The UI is embedded from `internal/httpapi/webdist`, which only `make web`
fills (git holds just a `.gitkeep`); a bare `go build` ships no UI. For UI
work, `make dev-api` runs the gateway with debug logging and `make dev` runs
Vite on :5173 proxying the API to it.

The binary's subcommands are `serve`, `clients`, `login-url`, `passwd`,
`vacuum`, `backup` and `restore` (`cmd/claudication`).

The tests do not need credentials or a network. Anything that probes the real
API is a script under `scripts/`, run by hand, and says so. A package whose
tests build an HTTP client calls `testenv.Offline` from its `TestMain`, which
points every proxy at a dead port so a test that forgets its fake fails
instead of reaching the real API (`go doc ./internal/testenv`).

## Conventions

- Comments say *why*, and record what was measured. The measurement tables in
  `internal/relay/passes`, `internal/relay`, `internal/provider/anthropic` and
  `internal/provider/openai` are the reason nobody has to reverse the client
  again; keep them accurate or delete them, but do not let them drift.
- Commit messages are imperative and explain the reasoning, not the diff.
  Commits are authored by the repository owner and carry no co-author or
  generated-by trailers.
- The UI is Tailwind 4 with an MD3-flavoured token set in
  `web/src/ui/styles/index.css`. Use the tokens (`text-on-surface`,
  `bg-surface-container`, `state-layer`), not raw colours.

## Deploying

`scripts/deploy.sh [ref]` is the one way to put a build on a gateway host: it
builds the pushed ref (HEAD by default) on the build machine from the remote
repository, so push first, and hands it to `install.sh`'s guarded upgrade.
Never copy or swap a binary by hand — doing that on 2026-09-24 left the gateway
down.

`scripts/install.sh` installs or updates a systemd or OpenRC service and writes
`/etc/claudication/config.yaml` on first run. An update is a handover, not a
stop: `serve` is a supervisor holding the sockets plus a worker, and a reload
swaps the worker without refusing a connection (`go doc ./internal/handover`,
[`docs/deploying.md`](docs/deploying.md)). State — the database and the
sealing key — lives in the state directory and never in config.
`claudication backup FILE` takes a consistent snapshot without stopping the
service; that file holds the sealing key and every stored token together, so it
is exactly as sensitive as the state directory.
