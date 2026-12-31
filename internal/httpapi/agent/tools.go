package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"claudication/internal/api"
	"claudication/internal/httpapi/httpx"
	"claudication/internal/mcp"
	"claudication/internal/service/clientconfig"
	"claudication/internal/service/clients"
	"claudication/internal/service/install"
	"claudication/internal/service/limits"
	modelsvc "claudication/internal/service/models"
	"claudication/internal/store"
)

// perChat is what every tool that changes a name tells the agent, because
// the difference is the one an agent asked to "switch model" most needs: a
// name is the client's, for every chat it has.
const perChat = "A model name serves every chat of this client, on every machine it is set up on, from the next request. " +
	"To switch only the chat you are in, use the client's own model picker instead — /model in Claude Code and Codex, " +
	"ctrl+l in crush, /models in opencode — and leave this alone."

// bindingSchema is a binding's two forms, as a tool takes them.
const bindingProps = `"model": {"type": "string", "description": "A real model id from model_list, where it lists models, e.g. claude-opus-5-5 or gpt-6.1-sol. Give this or follows, not both."},
    "follows": {"type": "string", "description": "A model family from model_list, where it lists families, e.g. claude:opus, claude:sonnet, openai:sol. Give this or model, not both."}`

func (a *Agent) tools() []mcp.Tool {
	return []mcp.Tool{
		{
			Name: "status", Title: "Gateway and client status", ReadOnly: true,
			Description: "This client's standing at the claudication gateway: whether the gateway is accepting requests, " +
				"this client's limits (requests per period, token budget per day) and what it has used of them, " +
				"its requests open now, and its estimated share of each provider's subscription windows (the 5-hour " +
				"and the 7-day) across the accounts the gateway pools. Use it to explain a rate limit or decide " +
				"whether to switch to a lighter model. For how full the subscriptions are, when they reset and what " +
				"this client spent since a moment, use usage. Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        a.status,
		},
		{
			Name: "usage", Title: "Subscription usage", ReadOnly: true,
			Description: "How full the subscriptions behind the gateway are, per provider (Claude, ChatGPT): for the " +
				"5-hour and the 7-day window, used_percent of the pooled accounts — everything using them, not " +
				"only this client — how many accounts are full, and when room first comes back; and " +
				"spent_percent, this client's estimated part of it. With since (an RFC 3339 time, such as when " +
				"your task began), spent_since_percent is what this client spent since then. With used_at or " +
				"spent_at (percentages), alerts says in a sentence each threshold crossed: used_at against " +
				"used_percent, spent_at against what this client spent — since `since` when given, else in the " +
				"window. Figures are polled every few minutes and the client's are estimated from its share of " +
				"the gateway's traffic. Changes nothing.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "since": {"type": "string", "format": "date-time", "description": "Count this client's spending from this moment, e.g. when the current task began: 2026-12-14T09:30:00Z."},
    "used_at": {"type": "array", "items": {"type": "number", "minimum": 0, "maximum": 100}, "description": "Say when a subscription window is at least this full, in percent: [80, 95]."},
    "spent_at": {"type": "array", "items": {"type": "number", "minimum": 0, "maximum": 100}, "description": "Say when this client has spent at least this much of a window, in percent: [5]."}
  },
  "additionalProperties": false
}`),
			Call: a.usage,
		},
		{
			Name: "model_list", Title: "Models this client may use", ReadOnly: true,
			Description: "What this client's model names may be bound to now, with each one's context window, " +
				"output limit, effort levels and whether it takes images. Where the gateway offers a provider's " +
				"models by family (the operator's choice, and the default), each family once (follows claude:opus, " +
				"openai:sol...), served by the newest version of it the serving account has or the one version " +
				"the operator set it to, its limits the smallest of the versions that may serve it; otherwise " +
				"each real model. Only what an account connected to the gateway serves now and the " +
				"operator allows this client (on its Models page) is listed: the agent can only switch to allowed " +
				"models. So any model here is a valid model, and any follows a valid follows, for model_bind and " +
				"model_add. Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        a.listModels,
		},
		{
			Name: "client", Title: "This client", ReadOnly: true,
			Description: "This client as the gateway knows it: its name and type (Claude Code, Codex, crush, opencode " +
				"or custom), the API it speaks, and each of its model names — the names its configuration asks for " +
				"— with what each is bound to, the real model and provider that serves it now, and why not when it " +
				"cannot be served. Also its MCP authorization — each capability its agent may be granted, with whether " +
				"this client holds it (authorization) — and whether it takes model names of its own beyond its type's. " +
				"Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        a.client,
		},
		{
			Name: "chat_list", Title: "This client's recent chats", ReadOnly: true,
			Description: "This client's chats over the last week, most recent first: each one's id, the title the " +
				"gateway shows for it, when it was last active, and its requests and models. The id is what chat_rename " +
				"takes. The chat this call comes from is marked current when the client says which it is (Codex " +
				"does); otherwise the most recently active one is usually it. Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        a.chats,
		},
		{
			Name: "agent_list", Title: "This client's sessions and their cost", ReadOnly: true,
			Description: "This client's sessions (its chats) over the last week, most recently active first — for an " +
				"orchestrator running a fleet, each one a managed agent: its id and title, when it was last active, its " +
				"requests, and — the point of this tool — its tokens broken down by model, so you can see which agent on " +
				"which model is spending. Each session also carries its context size now (what it resends each turn) and " +
				"how often it compacted. With since (an RFC 3339 time, such as when a run began) tokens are counted from " +
				"then; without it, the last week. With chat_id, only that one session. The shared ceiling is reported " +
				"once under \"key\": this client's single key's token budget and what the whole fleet has spent of it in " +
				"the budget window, since every session here draws on the same key — so stopping one agent frees budget " +
				"for the others. open_now and the key budget are the key's, not per session. A session given its own " +
				"ceiling with session_budget shows that budget and what is left beside it, and the gateway enforces " +
				"it. For how full the provider subscriptions are, use usage. Changes nothing.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "since": {"type": "string", "format": "date-time", "description": "Count each session's tokens from this moment, e.g. when a run began: 2026-12-14T09:30:00Z. Default: the last week."},
    "chat_id": {"type": "string", "description": "Only this session, by its id from the chat_list or agent_list tool. Default: every session."}
  },
  "additionalProperties": false
}`),
			Call: a.agents,
		},
		{
			Name: "run_usage", Title: "A run's cost across its fleet", ReadOnly: true,
			Description: "The spend of a run you opened with run_open, by its token — a fleet of agents an orchestrator " +
				"summoned, which unlike this client's own sessions (agents) may span several machines and keys. It is " +
				"summed across every key and machine whose requests carry the run's token: tokens broken down by agent " +
				"(the X-Claudication-Agent label each was given) and by model, so you see which agent on which box is " +
				"spending. With since (an RFC 3339 time, such as when the run began) the breakdown is counted from then; " +
				"without it, the last week. When the run has a budget (run_open or run_budget), its ceiling, what the " +
				"whole run has spent in the last " + limits.BudgetWindow.String() + " and what is left are reported too. " +
				"You see the whole run only for a run you opened; for any other token you see only your own key's part of " +
				"it. Changes nothing.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "run": {"type": "string", "description": "The run token from run_open."},
    "since": {"type": "string", "format": "date-time", "description": "Count the run's tokens from this moment, e.g. when it began: 2026-12-14T09:30:00Z. Default: the last week."}
  },
  "required": ["run"],
  "additionalProperties": false
}`),
			Call: a.runUsage,
		},
		{
			Name: "run_list", Title: "The runs you have open", ReadOnly: true,
			Description: "The runs this client has open (run_open), each with its token, its budget (0 when it groups " +
				"but is not gated), what it has spent in the last " + limits.BudgetWindow.String() + " and what is left, " +
				"and when it opened — so an orchestrator finds the runs it is driving without having kept their tokens. " +
				"Only runs this client opened. Runs are held in memory, so a gateway restart clears them. Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        a.runList,
		},
		{
			Name: "chat_rename", Title: "Name a chat",
			Description: grantNeeded("chats") + "Sets the title the gateway shows for one of this client's chats — in its admin UI's chat " +
				"list and request log — as an administrator's rename does: it replaces the title the client gave " +
				"the chat itself (Claude Code, crush and opencode name their chats) or the gateway generated, and " +
				"neither renames it after. It does not rename the chat inside the client. chat_id is an id from the " +
				"chat_list tool; without it, the chat this call comes from, when the client says which (Codex does; " +
				"Claude Code, crush and opencode do not, so give the id).",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "title": {"type": "string", "minLength": 1, "maxLength": 120, "description": "The chat's new title: a few words, at most 120 characters."},
    "chat_id": {"type": "string", "description": "The chat's id, from the chat_list tool. Optional when the client says which chat this call comes from."}
  },
  "required": ["title"],
  "additionalProperties": false
}`),
			Call: a.need("chats", "chat_rename", a.renameChat),
		},
		{
			Name: "model_bind", Title: "Switch a model name", Destructive: true,
			Description: grantNeeded("models") + "Binds one of this client's model names (from the client tool) to another model " +
				"or moving target from model_list; only what model_list offers is accepted — the models the operator " +
				"allows this client, so the agent can only switch to allowed models. " + perChat +
				" The client reads a model's limits from its configuration file, so after binding a name to a model " +
				"with another context window or effort levels, run config_update to catch the file up.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "The client's model name to rebind, as the client tool lists it: large, opus, main..."},
    ` + bindingProps + `
  },
  "required": ["name"],
  "additionalProperties": false
}`),
			Call: a.need("models", "model_bind", a.bindModel),
		},
		{
			Name: "model_add", Title: "Add a model name",
			Description: grantNeeded("models") + "Gives this client a model name of its own beside its type's, bound to a model " +
				"or moving target from model_list, which are the models the operator allows this client (the newest " +
				"Claude Opus when neither is given), for its model " +
				"picker to list — only on a type that takes them (the client tool says). The client lists it once its " +
				"configuration is updated: run config_update after. " + perChat,
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "pattern": "^[a-z0-9][a-z0-9.-]{0,63}$", "description": "The new name: lower-case letters, digits, dots and dashes, up to 64, not one the client has."},
    ` + bindingProps + `
  },
  "required": ["name"],
  "additionalProperties": false
}`),
			Call: a.need("models", "model_add", a.addModel),
		},
		{
			Name: "model_remove", Title: "Remove a model name", Destructive: true,
			Description: grantNeeded("models") + "Takes away a model name that was added to this client (model_add, or on its " +
				"page); its type's own names stay. A chat still asking for the name is refused from its next " +
				"request. Run config_update after, so the client's picker stops listing it.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "The added model name to remove."}
  },
  "required": ["name"],
  "additionalProperties": false
}`),
			Call: a.need("models", "model_remove", a.removeModel),
		},
		{
			Name: "model_mode", Title: "Switch naming mode", Destructive: true,
			Description: grantNeeded("models") + "Switches how this client names models: **binding**, its own names (the ones " +
				"model_bind, model_add and model_remove act on), each served by what it is bound to; or **direct**, real " +
				"model ids less the ones the operator switched off for it. Only a custom client has the choice — a typed " +
				"client always uses its type's names, and this refuses for one. Switching keeps both sets stored, so it is " +
				"reversible. Run config_update after so the client's files match.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "mode": {"type": "string", "enum": ["binding", "direct"], "description": "binding: its own names. direct: real model ids it is allowed."}
  },
  "required": ["mode"],
  "additionalProperties": false
}`),
			Call: a.need("models", "model_mode", a.setMode),
		},
		{
			Name: "config_update", Title: "Update this client's configuration",
			Description: grantNeeded("config") + "Makes the one-line command that rewrites this client's configuration files " +
				"on a machine already set up with it: its model names, what each serves and each one's limits. The " +
				"command is the admin page's Update config: it carries no key and keeps the key on the machine, " +
				"works once, for fifteen minutes, and changes nothing on a machine never set up with this client. " +
				"It points the files at the address the client was set up with. " +
				"Run it yourself with your shell tool on the machine to update (curl into sh on Linux and macOS, " +
				"irm into iex in PowerShell on Windows), then restart the client — or start a new session — for it " +
				"to read the files.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "platform": {"type": "string", "enum": ["unix", "windows"], "description": "unix for Linux and macOS (sh), windows for PowerShell."}
  },
  "required": ["platform"],
  "additionalProperties": false
}`),
			Call: a.need("config", "config_update", a.updateConfig),
		},
		{
			Name: "session_budget", Title: "Budget one session", Destructive: true,
			Description: grantNeeded("spend") + "Sets a token budget on **one session** of this client — one chat, by its id from the " +
				"agent_list or chat_list tool — so the gateway refuses that session's next request once it has spent that many " +
				"tokens in the last " + limits.BudgetWindow.String() + ", with the same rate-limit error the key budget gives. For an orchestrator: a " +
				"ceiling on one agent it manages, while the key's own budget still bounds the whole fleet. tokens is the " +
				"budget; 0 clears it. Takes effect from the session's next request; a session already over it is refused " +
				"at once. Budgets are held in memory and cleared if the gateway restarts, so set them again then. See the " +
				"agent_list tool for each session's budget and what is left.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "chat_id": {"type": "string", "description": "The session to budget, by its id from the agent_list or chat_list tool. Optional only when the client says which chat this call comes from (Codex does; Claude Code does not)."},
    "tokens": {"type": "integer", "minimum": 0, "description": "The session's token budget over the last 24 hours, counted like the key budget (input + output + cache). 0 clears it."}
  },
  "required": ["tokens"],
  "additionalProperties": false
}`),
			Call: a.need("spend", "session_budget", a.setSessionBudget),
		},
		{
			Name: "run_open", Title: "Open a run", Destructive: true,
			Description: grantNeeded("spend") + "Opens a **run**: one budgeted group for a whole fleet of agents you are about to " +
				"summon, including peers on other machines under their own keys — which neither the key budget nor a " +
				"session budget can span. Returns an unguessable run token. Give each agent you summon that token as the " +
				"header " + api.HeaderRun + " (in Claude Code, ANTHROPIC_CUSTOM_HEADERS set in its env or settings before " +
				"launch, inherited by its subagents) and a distinct " + api.HeaderAgent + " label; every instance carrying " +
				"the same token is one run, and the gateway sums — and, with a budget, gates — their combined spend across " +
				"all of them. tokens is an optional budget for the whole run over the last " + limits.BudgetWindow.String() +
				" (0 or omitted opens it ungated; set or change it later with run_budget). Held in memory and cleared " +
				"if the gateway restarts; close it with run_close when the run ends, and read it with run_usage.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "tokens": {"type": "integer", "minimum": 0, "description": "An optional token budget for the whole run over the last 24 hours, counted like the key budget (input + output + cache). 0 or omitted opens it ungated."}
  },
  "additionalProperties": false
}`),
			Call: a.need("spend", "run_open", a.openRun),
		},
		{
			Name: "run_budget", Title: "Budget a run", Destructive: true,
			Description: grantNeeded("spend") + "Sets or changes the token budget on a run you opened (run_open), by its token, so " +
				"the gateway refuses the run's next request — on any of the keys that carry it — once the run has spent " +
				"that many tokens in the last " + limits.BudgetWindow.String() + ", with the same rate-limit error the key " +
				"budget gives. tokens is the budget; 0 clears it (the run stays open and still groups). Only a run you " +
				"opened. See run_usage for what the run has spent.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "run": {"type": "string", "description": "The run token from run_open."},
    "tokens": {"type": "integer", "minimum": 0, "description": "The run's token budget over the last 24 hours, counted like the key budget. 0 clears it."}
  },
  "required": ["run", "tokens"],
  "additionalProperties": false
}`),
			Call: a.need("spend", "run_budget", a.setRunBudget),
		},
		{
			Name: "run_close", Title: "Close a run", Destructive: true,
			Description: grantNeeded("spend") + "Closes a run you opened (run_open), by its token: its budget stops being enforced " +
				"and later requests carrying the token are no longer grouped into it. The spend already recorded stays, so " +
				"run_usage still reads it. Only a run you opened.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "run": {"type": "string", "description": "The run token from run_open."}
  },
  "required": ["run"],
  "additionalProperties": false
}`),
			Call: a.need("spend", "run_close", a.closeRun),
		},
		{
			Name: "pref_chat_naming", Title: "Toggle chat naming", Destructive: true,
			Description: grantNeeded("prefs") + "Turns on or off whether the gateway names this client's chats — the title it " +
				"asks the chat's own model for, under this client's key, when the client does not name its own chats. Off, the " +
				"gateway names none and spends nothing on it; a title an operator or chat_rename set stays. Matters only for a " +
				"type whose chats the gateway names (the client tool says); a type that names its own is unaffected.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "enabled": {"type": "boolean", "description": "true to let the gateway name this client's chats, false to stop."}
  },
  "required": ["enabled"],
  "additionalProperties": false
}`),
			Call: a.need("prefs", "pref_chat_naming", a.setChatNaming),
		},
		{
			Name: "pref_image_fit", Title: "Toggle image fit", Destructive: true,
			Description: grantNeeded("prefs") + "Turns on or off image-fit: when a request of this client carries more than 20 " +
				"images, each over 2000 px is downscaled so Claude does not refuse it (it refuses a request over 20 images with " +
				"any above that size). Off, images go up byte for byte. It changes only what a Claude request over the limit " +
				"sends; everything else is untouched.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "enabled": {"type": "boolean", "description": "true to shrink oversize images on requests carrying more than 20, false to send them as-is."}
  },
  "required": ["enabled"],
  "additionalProperties": false
}`),
			Call: a.need("prefs", "pref_image_fit", a.setImageFit),
		},
	}
}

// self is the client this call's key belongs to, read afresh.
func (a *Agent) self(ctx context.Context) (store.Client, error) {
	key, ok := httpx.APIKey(ctx)
	if !ok || key.ClientType == "" {
		// The gateway's own key is no client; nothing reaches here without
		// a key, but one that is no client has nothing to be told about.
		return store.Client{}, mcp.Refuse("this key belongs to no client")
	}
	c, err := a.d.Store.Client(ctx, key.ID)
	if errors.Is(err, store.ErrClientNotFound) {
		return store.Client{}, mcp.Refuse("this key belongs to no client")
	}
	return c, err
}

// ── read ────────────────────────────────────────────────────────────────────

func (a *Agent) status(ctx context.Context, _ json.RawMessage) (any, error) {
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	cfg := a.d.Config
	count, period, own := c.RPMLimit, c.Period(), true
	if count == 0 {
		count, period, own = cfg.Limits.RequestsPerMinute, time.Minute, false
	}
	// Counted in SQL, two sums over one range: an agent may poll this, and a
	// busy client's day is thousands of rows not worth reading each time.
	now := time.Now()
	inPeriod, day, err := a.d.Store.KeyActivity(ctx, c.ID, now.Add(-period), now.Add(-limits.BudgetWindow))
	if err != nil {
		return nil, err
	}
	lim := map[string]any{
		"requests":         count,
		"per_seconds":      int(period.Seconds()),
		"requests_default": !own,
		"token_budget":     c.TokenBudget,
		"budget_hours":     int(limits.BudgetWindow.Hours()),
	}
	if c.TokenBudget == 0 {
		lim["token_budget_note"] = "0 is no budget"
	}
	use := map[string]any{
		"requests_in_period":      inPeriod,
		"tokens_in_budget_window": day,
		"open_now":                a.d.InFlight.Open(c.ID),
		"history_recorded":        cfg.Usage.Enabled(),
	}
	out := map[string]any{
		"gateway": map[string]any{"accepting": a.d.Enabled.On()},
		"client":  map[string]any{"name": c.Name, "type": c.Type, "agent_granted": grantedKeys(c)},
		"limits":  lim,
		"usage":   use,
	}
	if share, ok := a.share(ctx, c.ID); ok {
		out["subscription_share"] = share
		out["subscription_share_note"] = "Percent of each provider's pooled 5-hour and 7-day windows this client used, estimated " +
			"from its share of the gateway's traffic on each account; anything else using the same accounts is counted as " +
			"the gateway's clients."
	}
	return out, nil
}

func (a *Agent) usage(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Since   string    `json:"since"`
		UsedAt  []float64 `json:"used_at"`
		SpentAt []float64 `json:"spent_at"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	q := UsageQuery{UsedAt: in.UsedAt, SpentAt: in.SpentAt}
	if s := strings.TrimSpace(in.Since); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return nil, &mcp.ParamsError{Message: "since is an RFC 3339 time, such as 2026-12-14T09:30:00Z"}
		}
		if t.After(time.Now()) {
			return nil, &mcp.ParamsError{Message: "since is in the future"}
		}
		q.Since = t
	}
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	u, ok := a.d.Usage(ctx, c.ID, q)
	if !ok {
		return nil, mcp.Refuse("this gateway keeps no request history, so it cannot say what this client spent")
	}
	return u, nil
}

// facts are a model's limits, read off the gateway's model list.
type facts struct {
	ContextWindow int      `json:"context_window,omitempty"`
	MaxOutput     int      `json:"max_output_tokens,omitempty"`
	Effort        []string `json:"effort_levels,omitempty"`
	Images        *bool    `json:"images,omitempty"`
}

// factsByID reads each model's facts off the gateway's model list; a list
// that cannot be read leaves them out, and the choices still list.
func (a *Agent) factsByID(ctx context.Context) map[string]facts {
	out := map[string]facts{}
	body, err := a.d.Models.List(ctx)
	if err != nil {
		return out
	}
	var l struct {
		Data []clientconfig.Model `json:"data"`
	}
	if json.Unmarshal(body, &l) != nil {
		return out
	}
	for _, m := range l.Data {
		f := facts{Effort: clientconfig.Efforts(&m)}
		if m.MaxInputTokens != nil {
			f.ContextWindow = *m.MaxInputTokens
		}
		if m.MaxTokens != nil {
			f.MaxOutput = *m.MaxTokens
		}
		if m.Capabilities.ImageInput != nil {
			f.Images = m.Capabilities.ImageInput.Supported
		}
		out[store.ModelKey(m.ID)] = f
	}
	return out
}

func (a *Agent) listModels(ctx context.Context, _ json.RawMessage) (any, error) {
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	known := a.factsByID(ctx)
	// What the client's names may be bound to, as its page offers them:
	// where a provider is offered by family, each family and no version —
	// which version a family serves is the operator's choice for the whole
	// gateway; otherwise each model.
	type entry struct {
		Model    string         `json:"model,omitempty"`
		Follows  clients.Follow `json:"follows,omitempty"`
		Title    string         `json:"title"`
		Provider string         `json:"provider"`
		Serving  string         `json:"serving,omitempty"`
		Versions []string       `json:"versions,omitempty"`
		facts
	}
	// Only what the client is allowed: the operator's Models page is what
	// bounds what its agent may switch it to.
	choices := a.d.Models.Choices(ctx, c.ModelsOff)
	if c.Mode == clients.Direct {
		choices = a.d.Models.Available(ctx, c.ModelsOff)
	}
	models := []entry{}
	for _, ch := range choices {
		e := entry{Model: ch.Model, Follows: ch.Follows, Title: ch.Title, Provider: clients.ProviderTitle(ch.Provider),
			facts: known[store.ModelKey(ch.Serving)]}
		if ch.Follows != "" {
			e.Serving, e.Versions = ch.Serving, ch.Versions
			e.facts = smallestFacts(known, ch.Versions)
		}
		models = append(models, e)
	}
	out := map[string]any{"models": models}
	if c.Mode == clients.Direct {
		out["note"] = "This client names real models: it asks for any of these ids by itself, and has no names to bind. " +
			"A family's id (claude-opus) is served by the newest version of it the serving account has."
	} else {
		out["note"] = "Bind a name with model_bind to a family (its follows) or to a model (its id), as listed. Which " +
			"version a family serves is the gateway's: the newest the serving account has, or one the operator set. " + perChat
	}
	return out, nil
}

// smallestFacts are a family's facts: its versions' smallest window and
// output limit, since any of them may serve a request, and the newest's
// efforts and images.
func smallestFacts(known map[string]facts, versions []string) facts {
	var f facts
	first := true
	for _, v := range versions {
		k, ok := known[store.ModelKey(v)]
		if !ok {
			continue
		}
		if first {
			f, first = k, false
			continue
		}
		if k.ContextWindow > 0 && (f.ContextWindow == 0 || k.ContextWindow < f.ContextWindow) {
			f.ContextWindow = k.ContextWindow
		}
		if k.MaxOutput > 0 && (f.MaxOutput == 0 || k.MaxOutput < f.MaxOutput) {
			f.MaxOutput = k.MaxOutput
		}
	}
	return f
}

func (a *Agent) client(ctx context.Context, _ json.RawMessage) (any, error) {
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	t := c.Spec()
	type name struct {
		Name        string         `json:"name"`
		Slot        string         `json:"slot"`
		Label       string         `json:"label"`
		Hint        string         `json:"hint,omitempty"`
		Field       string         `json:"field,omitempty"`
		Model       string         `json:"bound_model,omitempty"`
		Follows     clients.Follow `json:"bound_follows,omitempty"`
		Title       string         `json:"title"`
		Serving     string         `json:"serving"`
		Provider    string         `json:"provider,omitempty"`
		Unavailable string         `json:"unavailable,omitempty"`
		Removable   bool           `json:"removable"`
	}
	names := []name{}
	for _, sl := range c.Slots {
		spec, _ := t.SlotFor(sl.Slot)
		label := spec.Label
		if _, typed := t.Slot(sl.Slot); !typed {
			label = "added name"
		}
		b, why := a.d.Models.Resolve(ctx, c.ModelsOff, store.Binding{Model: sl.Model, Follows: sl.Follows})
		names = append(names, name{Name: sl.Name, Slot: sl.Slot, Label: label, Hint: spec.Hint, Field: spec.Field,
			Model: sl.Model, Follows: sl.Follows, Title: b.Title, Serving: b.Serving,
			Provider: clients.ProviderTitle(b.Provider), Unavailable: why, Removable: t.Removable(sl.Slot)})
	}
	apiTitle := "Anthropic Messages and OpenAI Responses"
	if t.API != "" {
		apiTitle = t.API.Title()
	}
	out := map[string]any{
		"id": c.ID, "name": c.Name, "type": t.ID, "type_label": t.Label, "api": apiTitle,
		"mode":              c.Mode,
		"authorization":     authorization(c),
		"takes_added_names": t.ExtraSlots != "",
		"configured":        c.ConfiguredAt != nil,
		"model_names":       names,
		"picker":            perChat,
	}
	if t.ExtraHint != "" {
		out["added_names_hint"] = t.ExtraHint
	}
	if c.Mode == clients.Direct {
		out["note"] = "This client is in direct mode: it asks for real model ids (model_list), and its names are kept but unused."
	}
	return out, nil
}

// chatWindow is how far back the chat_list tool reads.
const chatWindow = 7 * 24 * time.Hour

func (a *Agent) chats(ctx context.Context, _ json.RawMessage) (any, error) {
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	if !a.d.Config.Usage.Enabled() {
		return nil, mcp.Refuse("this gateway keeps no request history, so it has no chats to list")
	}
	rep, err := a.d.Store.ChatsIn(ctx, time.Now().Add(-chatWindow), store.MaxChatsPage, store.UsageScope{KeyID: c.ID})
	if err != nil {
		return nil, err
	}
	// Busiest first is the admin list's order; the one an agent is looking
	// for is the one it is in, which is the latest.
	sort.SliceStable(rep.Chats, func(i, j int) bool { return rep.Chats[i].Last.After(rep.Chats[j].Last) })
	type chat struct {
		ID       string   `json:"id"`
		Title    string   `json:"title"`
		Named    string   `json:"named_by,omitempty"`
		Last     string   `json:"last_active"`
		Requests int64    `json:"requests"`
		Models   []string `json:"models"`
		Current  bool     `json:"current,omitempty"`
	}
	current := conversation(ctx)
	out := []chat{}
	for i, ch := range rep.Chats {
		if i == 20 {
			break
		}
		e := chat{ID: ch.ID, Title: ch.Title, Last: ch.Last.UTC().Format(time.RFC3339), Requests: ch.Requests,
			Models: ch.Models, Current: ch.ID == current}
		if ch.TitleManual {
			e.Named = "by hand (an administrator, or chat_rename)"
		}
		out = append(out, e)
	}
	return map[string]any{"chats": out, "current": current}, nil
}

// agentsPage is the most sessions the agent_list tool lists at once, most
// recently active first — enough for a sizeable fleet, bounded so the context
// and model lookups stay cheap on a between-steps poll.
const agentsPage = 50

func (a *Agent) agents(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Since  string `json:"since"`
		ChatID string `json:"chat_id"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	since := time.Now().Add(-chatWindow)
	if s := strings.TrimSpace(in.Since); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return nil, &mcp.ParamsError{Message: "since is an RFC 3339 time, such as 2026-12-14T09:30:00Z"}
		}
		if t.After(time.Now()) {
			return nil, &mcp.ParamsError{Message: "since is in the future"}
		}
		since = t
	}
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	if !a.d.Config.Usage.Enabled() {
		return nil, mcp.Refuse("this gateway keeps no request history, so it has no sessions to list")
	}
	// Each session this key owns, with its title, context and totals, as the
	// chat_list tool reads them — scoped to this client's key.
	rep, err := a.d.Store.ChatsIn(ctx, since, store.MaxChatsPage, store.UsageScope{KeyID: c.ID})
	if err != nil {
		return nil, err
	}
	// The one thing the chat rollup lacks: tokens per (session, model), folded
	// onto each session below so an orchestrator sees which model an agent is
	// spending on.
	models, err := a.d.Store.KeyChatModels(ctx, c.ID, since)
	if err != nil {
		return nil, err
	}
	byChat := map[string][]store.ChatModelTokens{}
	for _, m := range models {
		byChat[m.ConversationID] = append(byChat[m.ConversationID], m)
	}

	// Most recently active first: the agents an orchestrator is running now,
	// not the ones that cost the most (the chat_list tool's order).
	sort.SliceStable(rep.Chats, func(i, j int) bool { return rep.Chats[i].Last.After(rep.Chats[j].Last) })

	current := conversation(ctx)
	wanted := strings.TrimSpace(in.ChatID)

	type tokenKinds struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Cache     int64 `json:"cache"`
		Reasoning int64 `json:"reasoning,omitempty"`
		Total     int64 `json:"total"`
	}
	type modelSpend struct {
		Model    string     `json:"model"`
		Requests int64      `json:"requests"`
		Errors   int64      `json:"errors,omitempty"`
		Tokens   tokenKinds `json:"tokens"`
	}
	type session struct {
		ChatID   string            `json:"chat_id"`
		Title    string            `json:"title,omitempty"`
		Named    string            `json:"named_by,omitempty"`
		Surface  string            `json:"surface,omitempty"`
		Last     string            `json:"last_active"`
		Current  bool              `json:"current,omitempty"`
		Requests int64             `json:"requests"`
		Turns    int64             `json:"turns"`
		Errors   int64             `json:"errors,omitempty"`
		Tokens   tokenKinds        `json:"tokens"`
		Context  store.ChatContext `json:"context"`
		ByModel  []modelSpend      `json:"by_model"`
		// Budget is this session's own ceiling, when session_budget set one:
		// token_budget, budget_hours, and (when readable) spent_in_window and
		// left. Absent when the session has no budget of its own.
		Budget map[string]any `json:"budget,omitempty"`
	}

	agents := []session{}
	for _, ch := range rep.Chats {
		if wanted != "" && ch.ID != wanted {
			continue
		}
		if len(agents) == agentsPage {
			break
		}
		e := session{
			ChatID: ch.ID, Title: ch.Title, Surface: ch.Surface,
			Last: ch.Last.UTC().Format(time.RFC3339), Current: ch.ID == current,
			Requests: ch.Requests, Turns: ch.Turns, Errors: ch.Errors,
			Context: ch.Context, ByModel: []modelSpend{},
		}
		if ch.TitleManual {
			e.Named = "by hand (an administrator, or chat_rename)"
		}
		for _, m := range byChat[ch.ID] {
			cache := m.CacheReadTokens + m.CacheWriteTokens
			total := m.InputTokens + m.OutputTokens + cache
			e.ByModel = append(e.ByModel, modelSpend{
				Model: m.Model, Requests: m.Requests, Errors: m.Errors,
				Tokens: tokenKinds{Input: m.InputTokens, Output: m.OutputTokens, Cache: cache,
					Reasoning: m.ReasoningTokens, Total: total},
			})
			e.Tokens.Input += m.InputTokens
			e.Tokens.Output += m.OutputTokens
			e.Tokens.Cache += cache
			e.Tokens.Reasoning += m.ReasoningTokens
			e.Tokens.Total += total
		}
		// Its own budget, when one was set for it (session_budget) — the
		// ceiling and, read from the same tracker the gateway enforces against,
		// what is spent in the window and what is left.
		if bud := a.d.SessionBudgets.Budget(c.ID, ch.ID); bud > 0 {
			b := map[string]any{"token_budget": bud, "budget_hours": int(limits.BudgetWindow.Hours())}
			if spent, err := a.d.SessionBudgets.SpentBy(ctx, c.ID, ch.ID); err == nil {
				b["spent_in_window"] = spent
				b["left"] = max(int64(0), bud-spent)
			}
			e.Budget = b
		}
		agents = append(agents, e)
	}
	if wanted != "" && len(agents) == 0 {
		return nil, mcp.Refuse("no session " + wanted + " of this client's in that window; the chat_list tool lists them")
	}

	// The ceiling they share: the key's budget-window spend and limit, read
	// once for the whole fleet since the budget is per key. The same figures
	// status reports; period only picks KeyActivity's first window, which the
	// requests count (discarded here) uses.
	now := time.Now()
	period := c.Period()
	if c.RPMLimit == 0 {
		period = time.Minute
	}
	_, day, err := a.d.Store.KeyActivity(ctx, c.ID, now.Add(-period), now.Add(-limits.BudgetWindow))
	if err != nil {
		return nil, err
	}
	key := map[string]any{
		"token_budget":            c.TokenBudget,
		"budget_hours":            int(limits.BudgetWindow.Hours()),
		"tokens_in_budget_window": day,
		"open_now":                a.d.InFlight.Open(c.ID),
	}
	if c.TokenBudget == 0 {
		key["token_budget_note"] = "0 is no budget"
	}

	out := map[string]any{
		"since":  since.UTC().Format(time.RFC3339),
		"agents": agents,
		"key":    key,
		"note": "Each agent is one of this client's sessions (chats) — for an orchestrator, one managed agent — with its " +
			"tokens since `since`, broken down by model. The token budget is this client's one key's, shared by every " +
			"session here, so stopping one agent frees it for the others; open_now and the budget are the whole key's, " +
			"not per session. For subscription fullness use the usage tool.",
	}
	if current != "" {
		out["current"] = current
	}
	return out, nil
}

func (a *Agent) renameChat(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Title  string `json:"title"`
		ChatID string `json:"chat_id"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, "", "", &mcp.ParamsError{Message: "a title cannot be empty"}
	}
	id := strings.TrimSpace(in.ChatID)
	if id == "" {
		if id = conversation(ctx); id == "" {
			return nil, "", "", mcp.Refuse("this client does not say which chat a call comes from: give chat_id, from the chat_list tool")
		}
	}
	if !a.d.Config.Usage.Enabled() {
		return nil, id, "", mcp.Refuse("this gateway keeps no request history, so it cannot tell whose chat that is")
	}
	// Only a chat this client took part in: an id is a client's own, and one
	// of another client's is answered as one that does not exist.
	ok, err := a.d.Store.ChatOfKey(ctx, id, c.ID)
	if err != nil {
		return nil, id, "", err
	}
	if !ok {
		return nil, id, "", mcp.Refuse("no chat " + id + " of this client's; the chat_list tool lists them")
	}
	stored, err := a.d.Store.SetManualTitle(ctx, id, title)
	if err != nil {
		return nil, "", "", refusal(err)
	}
	return map[string]any{"chat_id": id, "title": stored}, "", "", nil
}

// ── manage ──────────────────────────────────────────────────────────────────

// manageCall is a write tool's own work: what it did, for the answer, and
// the name and model the audit row shows.
type manageCall func(ctx context.Context, c store.Client, args json.RawMessage) (out any, name, model string, err error)

// need is a write tool gated on one MCP class (internal/service/clients,
// Capabilities): refused unless the operator has granted the client that class,
// and every call, refused or not, logged and filed in the request log. A grant
// is a class, not a tool, so an operator grants exactly what a client's agent
// needs — a run's orchestrator can be let into Spend without being let rewrite
// the client's models (Models) or its config (Config).
func (a *Agent) need(capability, tool string, run manageCall) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, args json.RawMessage) (any, error) {
		c, err := a.self(ctx)
		if err != nil {
			return nil, err
		}
		var out any
		var name, model string
		off := !c.MayAgent(capability)
		if off {
			err = mcp.Refuse(refuseGrant(capability))
		} else {
			out, name, model, err = run(ctx, c, args)
		}
		a.audit(ctx, c, tool, name, model, err, off)
		return out, err
	}
}

// refuseGrant is what a write tool says when its capability is not granted: it
// names the capability by its label and where the operator grants it, and that
// the read tools need none.
func refuseGrant(capability string) string {
	return "this client's agent is not granted \"" + capabilityLabel(capability) + "\": an administrator grants it " +
		"under MCP authorization on the client's page in the gateway's admin UI. The read tools work without any grant."
}

// grantNeeded heads a write tool's description with the class it needs, named
// by its action-phrase label (internal/service/clients, Capabilities).
func grantNeeded(capability string) string {
	return "Needs the operator to have granted this client \"" + capabilityLabel(capability) + "\" under MCP " +
		"authorization on the client's page in the gateway's admin UI; without the grant this refuses and says so. "
}

// capabilityLabel is a class's action-phrase label, or its key if it has none.
func capabilityLabel(capability string) string {
	if ca, ok := clients.Cap(capability); ok {
		return ca.Label
	}
	return capability
}

// grantedKeys are the keys of the capabilities the client holds, in catalogue
// order: what status reports so an agent sees at a glance what it may do.
func grantedKeys(c store.Client) []string {
	keys := []string{}
	for _, ca := range clients.Capabilities {
		if c.MayAgent(ca.Key) {
			keys = append(keys, ca.Key)
		}
	}
	return keys
}

// authorization is every grantable capability with its label and whether the
// client holds it: the full catalogue the client tool reports, so an agent can
// see what it could be granted, not only what it is.
func authorization(c store.Client) []map[string]any {
	out := make([]map[string]any, 0, len(clients.Capabilities))
	for _, ca := range clients.Capabilities {
		out = append(out, map[string]any{"key": ca.Key, "label": ca.Label, "granted": c.MayAgent(ca.Key)})
	}
	return out
}

// audit files a manage call in the request log, under the client: the place
// the operator already reads what a client did, filtered by client, with the
// tool as its path. A change made is its own kind of row (store.UsageEvent,
// Change): it reached no upstream and spent nothing, so every chart and total
// steps over it, and it is not a refusal, so no refusal count does either.
// Refused calls are filed too, as refusals, with why — an agent trying what
// it may not is worth seeing.
func (a *Agent) audit(ctx context.Context, c store.Client, tool, name, model string, err error, gateOff bool) {
	info := callOf(ctx)
	status, why, refused := 200, "", err != nil
	var te *mcp.ToolError
	var pe *mcp.ParamsError
	switch {
	case err == nil:
	case errors.As(err, &te) && gateOff:
		status, why = 403, te.Message
	case errors.As(err, &te):
		status, why = 400, te.Message
	case errors.As(err, &pe):
		status, why = 400, pe.Message
	default:
		status, why = 500, "the gateway could not do it"
	}
	a.d.Log.Warn("client changed by its agent", "tool", tool, "client", c.ID, "name", c.Name,
		"model_name", name, "model", model, "status", status, "refused", why, "ip", info.ip,
		"request_id", httpx.RequestID(ctx))
	a.d.Record(store.UsageEvent{
		At: time.Now(), KeyID: c.ID, Path: Path + "/" + tool, Status: status,
		VirtualModel: name, Model: model, ConversationID: conversation(ctx),
		// A change made is a change, kind 3, which no aggregate counts and
		// no refusal count or filter takes for one; a change refused is a
		// refusal like any other.
		Client: info.client, IP: info.ip, Rejected: refused, Change: !refused, Error: why,
	})
}

// binding reads a model or a follow target, one of the two.
func binding(model, follows string) (store.Binding, error) {
	b := store.Binding{Model: strings.TrimSpace(model), Follows: clients.Follow(strings.TrimSpace(follows))}
	switch {
	case b.Model != "" && b.Follows != "":
		return b, &mcp.ParamsError{Message: "give model or follows, not both"}
	case b.Follows != "" && !b.Follows.Valid():
		return b, mcp.Refuse("no family " + string(b.Follows) + "; model_list lists them")
	}
	// A family given by its id (claude-opus) is bound as the family.
	return modelsvc.Normal(b), nil
}

// available refuses a binding the client cannot be offered now, as the admin
// API does: the same rule (internal/service/models, available.go), the same
// words.
func (a *Agent) available(ctx context.Context, c store.Client, b store.Binding) (string, error) {
	choice, why := a.d.Models.Bindable(ctx, c.ModelsOff, b)
	if why != "" {
		return "", mcp.Refuse(choice.Title + " is not available to this client: " + why + "; model_list lists what is")
	}
	return choice.Serving, nil
}

// slotNamed is the slot of a client's that has a name.
func slotNamed(c store.Client, name string) (store.ClientSlot, bool) {
	key := store.ModelKey(strings.TrimSpace(name))
	for _, sl := range c.Slots {
		if sl.Name == key {
			return sl, true
		}
	}
	return store.ClientSlot{}, false
}

func names(c store.Client) string {
	var out []string
	for _, sl := range c.Slots {
		out = append(out, sl.Name)
	}
	return strings.Join(out, ", ")
}

func (a *Agent) bindModel(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Name    string `json:"name"`
		Model   string `json:"model"`
		Follows string `json:"follows"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	if c.Mode == clients.Direct {
		return nil, in.Name, "", mcp.Refuse("this client asks for real model ids (direct mode) and has no names to bind")
	}
	sl, ok := slotNamed(c, in.Name)
	if !ok {
		return nil, in.Name, "", mcp.Refuse("this client has no model named " + in.Name + "; its names are " + names(c))
	}
	b, err := binding(in.Model, in.Follows)
	if err != nil {
		return nil, sl.Name, "", err
	}
	if b.Model == "" && b.Follows == "" {
		return nil, sl.Name, "", &mcp.ParamsError{Message: "give model or follows: what the name is to serve"}
	}
	serving, err := a.available(ctx, c, b)
	if err != nil {
		return nil, sl.Name, b.Model + string(b.Follows), err
	}
	if err := a.d.Store.SetSlot(ctx, c.ID, sl.Slot, "", b); err != nil {
		return nil, sl.Name, serving, refusal(err)
	}
	return map[string]any{
		"name": sl.Name, "bound_model": b.Model, "bound_follows": b.Follows, "serving": serving,
		"note": "Every chat of this client asking for " + sl.Name + " is served by " + serving +
			" from its next request. If its context window or effort levels differ from the last model's, run config_update.",
	}, sl.Name, serving, nil
}

func (a *Agent) addModel(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Name    string `json:"name"`
		Model   string `json:"model"`
		Follows string `json:"follows"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	name := strings.TrimSpace(in.Name)
	b, err := binding(in.Model, in.Follows)
	if err != nil {
		return nil, name, "", err
	}
	// The admin page's rule for a new name, the same helper: none given
	// follows the newest Opus whether or not an account serves it yet.
	b, choice, why := a.d.Models.NewSlot(ctx, c.ModelsOff, b)
	if why != "" {
		return nil, name, b.Model + string(b.Follows),
			mcp.Refuse(choice.Title + " is not available to this client: " + why + "; model_list lists what is")
	}
	serving := choice.Serving
	if err := a.d.Store.AddSlot(ctx, c.ID, name, b); err != nil {
		return nil, name, serving, refusal(err)
	}
	return map[string]any{
		"name": store.ModelKey(name), "serving": serving,
		"note": "Added. The client's picker lists it once its configuration is updated: run config_update.",
	}, name, serving, nil
}

func (a *Agent) removeModel(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	sl, ok := slotNamed(c, in.Name)
	if !ok {
		return nil, in.Name, "", mcp.Refuse("this client has no model named " + in.Name + "; its names are " + names(c))
	}
	if err := a.d.Store.RemoveSlot(ctx, c.ID, sl.Slot); err != nil {
		return nil, sl.Name, "", refusal(err)
	}
	return map[string]any{
		"removed": sl.Name,
		"note":    "Removed. Run config_update so the client's picker stops listing it.",
	}, sl.Name, "", nil
}

func (a *Agent) updateConfig(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Platform string `json:"platform"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	if in.Platform != "unix" && in.Platform != "windows" {
		return nil, "", "", &mcp.ParamsError{Message: "platform is unix or windows"}
	}
	if !clientconfig.Writes(c.Type) {
		return nil, "", "", mcp.Refuse("a custom client has no configuration files of the gateway's to update")
	}
	if !clientconfig.Updatable(c.Type) {
		return nil, "", "", mcp.Refuse(c.Spec().Label + " has no update command; it is set up again to change its configuration")
	}
	if c.ConfiguredAt == nil {
		return nil, "", "", mcp.Refuse("this client is not set up yet: its install command, on its page, sets it up")
	}
	// The address its machine was set up with, which the last command it
	// fetched recorded — never one read off this request, which behind a
	// proxy, or a path prefix, can be one the client cannot reach, and an
	// update writing it would cut the client off from the gateway.
	base := c.Base
	if base == "" {
		return nil, "", "", mcp.Refuse("the gateway does not know the address this client was set up with: it learns it " +
			"when an install or update command made on the client's page is run. An administrator can make one there once.")
	}
	// As the admin page does: bounded, and a list that cannot be read gives
	// files with each name at the defaults rather than no update.
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	list, err := a.d.Models.For(lctx, c.APIKey)
	cancel()
	if err != nil {
		a.d.Log.Warn("could not read a client's model list; writing its files without the models' facts", "id", c.ID, "err", err)
	}
	// One of the agent's own links: the command on the client's page, if
	// the operator has one waiting, stays as it is.
	token, expires, err := clientconfig.MakeUpdate(ctx, a.d.Store, a.d.Install, c, true, clientconfig.For(c, list), base)
	if err != nil {
		return nil, "", "", mcp.Refuse(err.Error())
	}
	windows := in.Platform == "windows"
	how := "Run it in a terminal (sh) on the machine to update."
	if windows {
		how = "Run it in PowerShell on the machine to update."
	}
	shell := map[bool]string{false: "sh", true: "ps1"}[windows]
	return map[string]any{
		"command":    install.Commands(base, token)[shell],
		"expires_at": expires.UTC().Format(time.RFC3339),
		"note": how + " It works once, until expires_at, carries no key and keeps the one on the machine. " +
			"Restart the client, or start a new session, for it to read the new files.",
	}, "", "", nil
}

func (a *Agent) setSessionBudget(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		ChatID string `json:"chat_id"`
		Tokens *int64 `json:"tokens"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	if in.Tokens == nil {
		return nil, "", "", &mcp.ParamsError{Message: "tokens is required: the session's budget for the last 24 hours, or 0 to clear it"}
	}
	if *in.Tokens < 0 {
		return nil, "", "", &mcp.ParamsError{Message: "tokens cannot be negative"}
	}
	// The session by its id, or the one the call comes from when the client
	// says which — Codex does, Claude Code does not, so it gives the id. The id
	// is the client's own to choose; a budget is scoped to this key, so it bites
	// only on this client's own requests under that id, even one not seen yet.
	id := strings.TrimSpace(in.ChatID)
	if id == "" {
		if id = conversation(ctx); id == "" {
			return nil, "", "", mcp.Refuse("this client does not say which chat a call comes from: give chat_id, from the agent_list or chat_list tool")
		}
	}
	if *in.Tokens > 0 && !a.d.Config.Usage.Enabled() {
		return nil, id, "", mcp.Refuse("this gateway keeps no request history, so it cannot measure a session's spend: a session budget needs recording on")
	}
	a.d.SessionBudgets.Set(c.ID, id, *in.Tokens)
	if *in.Tokens == 0 {
		return map[string]any{
			"chat_id": id, "token_budget": 0,
			"note": "Budget cleared; this session is bound only by the client's key budget.",
		}, id, "", nil
	}
	return map[string]any{
		"chat_id": id, "token_budget": *in.Tokens, "budget_hours": int(limits.BudgetWindow.Hours()),
		"note": "This session's next request is refused once it has spent this budget in the last " + limits.BudgetWindow.String() +
			", with a rate-limit error; the client's key budget still applies. The agent_list tool shows what is left. " +
			"Budgets are held in memory and cleared if the gateway restarts.",
	}, id, "", nil
}

// openRun mints a run and returns its token and how to carry it. The run is
// owned by this client's key, which is what lets only this client read the
// whole run or change its budget; any key may join it by carrying the token.
func (a *Agent) openRun(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Tokens int64 `json:"tokens"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	if in.Tokens < 0 {
		return nil, "", "", &mcp.ParamsError{Message: "tokens cannot be negative"}
	}
	if in.Tokens > 0 && !a.d.Config.Usage.Enabled() {
		return nil, "", "", mcp.Refuse("this gateway keeps no request history, so it cannot measure a run's spend: a run budget needs recording on")
	}
	token := a.d.Runs.Open(c.ID, in.Tokens)
	out := map[string]any{
		"run":          token,
		"run_header":   api.HeaderRun,
		"agent_header": api.HeaderAgent,
		"note": "Set the header " + api.HeaderRun + ": " + token + " on every agent you summon into this run (in Claude " +
			"Code, ANTHROPIC_CUSTOM_HEADERS in its env or settings before launch), with a distinct " + api.HeaderAgent +
			" label each. The gateway sums their combined spend across all keys and machines; read it with run_usage, and " +
			"close the run with run_close when it ends.",
	}
	if in.Tokens > 0 {
		out["token_budget"] = in.Tokens
		out["budget_hours"] = int(limits.BudgetWindow.Hours())
	}
	// No name on the audit row: the token is a capability, not for the log.
	return out, "", "", nil
}

// setRunBudget sets or clears the budget on a run this client opened.
func (a *Agent) setRunBudget(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Run    string `json:"run"`
		Tokens *int64 `json:"tokens"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	if in.Tokens == nil {
		return nil, "", "", &mcp.ParamsError{Message: "tokens is required: the run's budget for the last 24 hours, or 0 to clear it"}
	}
	if *in.Tokens < 0 {
		return nil, "", "", &mcp.ParamsError{Message: "tokens cannot be negative"}
	}
	run := strings.TrimSpace(in.Run)
	// Only the run's owner may budget it: the token alone lets a peer join a
	// run, not change what it spends against.
	if owner, ok := a.d.Runs.Owner(run); !ok || owner != c.ID {
		return nil, "", "", mcp.Refuse("no open run of yours with that token: open one with run_open, or it has been closed")
	}
	if *in.Tokens > 0 && !a.d.Config.Usage.Enabled() {
		return nil, "", "", mcp.Refuse("this gateway keeps no request history, so it cannot measure a run's spend: a run budget needs recording on")
	}
	a.d.Runs.SetBudget(run, *in.Tokens)
	if *in.Tokens == 0 {
		return map[string]any{"run": run, "token_budget": 0,
			"note": "Budget cleared; this run still groups its agents but is not gated."}, "", "", nil
	}
	return map[string]any{
		"run": run, "token_budget": *in.Tokens, "budget_hours": int(limits.BudgetWindow.Hours()),
		"note": "The run's next request, on any of the keys that carry it, is refused once the run has spent this budget " +
			"in the last " + limits.BudgetWindow.String() + ". See run_usage for what is left.",
	}, "", "", nil
}

// closeRun forgets a run this client opened.
func (a *Agent) closeRun(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Run string `json:"run"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	run := strings.TrimSpace(in.Run)
	if owner, ok := a.d.Runs.Owner(run); !ok || owner != c.ID {
		return nil, "", "", mcp.Refuse("no open run of yours with that token")
	}
	a.d.Runs.Close(run)
	return map[string]any{"run": run, "closed": true,
		"note": "Later requests carrying this token are no longer grouped or gated; the spend already recorded is kept, " +
			"and run_usage still reads it."}, "", "", nil
}

// runUsage reports a run's spend, broken down by agent and model. The whole run
// for the client that opened it; for any other token, only this key's own part
// of it, since a run spans keys and another's traffic is not this client's to
// read.
func (a *Agent) runUsage(ctx context.Context, args json.RawMessage) (any, error) {
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	var in struct {
		Run   string `json:"run"`
		Since string `json:"since"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	run := strings.TrimSpace(in.Run)
	if run == "" {
		return nil, &mcp.ParamsError{Message: "run is required: the token from run_open"}
	}
	if !a.d.Config.Usage.Enabled() {
		return nil, mcp.Refuse("this gateway keeps no request history, so it cannot report a run's usage")
	}
	since := time.Now().Add(-7 * 24 * time.Hour)
	if in.Since != "" {
		t, err := time.Parse(time.RFC3339, in.Since)
		if err != nil {
			return nil, &mcp.ParamsError{Message: "since must be an RFC 3339 time, e.g. 2026-12-14T09:30:00Z: " + err.Error()}
		}
		since = t
	}
	owner, known := a.d.Runs.Owner(run)
	mine := known && owner == c.ID
	scope := c.ID // only this key's part, unless this client owns the run
	if mine {
		scope = ""
	}
	rows, err := a.d.Store.RunAgentModels(ctx, run, scope, since)
	if err != nil {
		return nil, err
	}

	type tokenKinds struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Cache     int64 `json:"cache"`
		Reasoning int64 `json:"reasoning"`
		Total     int64 `json:"total"`
	}
	type modelSpend struct {
		Model    string     `json:"model"`
		Requests int64      `json:"requests"`
		Errors   int64      `json:"errors"`
		Tokens   tokenKinds `json:"tokens"`
	}
	type agentSpend struct {
		Agent   string       `json:"agent"`
		Tokens  tokenKinds   `json:"tokens"`
		ByModel []modelSpend `json:"by_model"`
	}
	byAgent := map[string]*agentSpend{}
	order := []string{}
	for _, m := range rows {
		ag := byAgent[m.Agent]
		if ag == nil {
			label := m.Agent
			if label == "" {
				label = "(unlabelled)"
			}
			ag = &agentSpend{Agent: label, ByModel: []modelSpend{}}
			byAgent[m.Agent] = ag
			order = append(order, m.Agent)
		}
		cache := m.CacheReadTokens + m.CacheWriteTokens
		total := m.InputTokens + m.OutputTokens + cache
		ag.ByModel = append(ag.ByModel, modelSpend{
			Model: m.Model, Requests: m.Requests, Errors: m.Errors,
			Tokens: tokenKinds{Input: m.InputTokens, Output: m.OutputTokens, Cache: cache,
				Reasoning: m.ReasoningTokens, Total: total},
		})
		ag.Tokens.Input += m.InputTokens
		ag.Tokens.Output += m.OutputTokens
		ag.Tokens.Cache += cache
		ag.Tokens.Reasoning += m.ReasoningTokens
		ag.Tokens.Total += total
	}
	agents := []agentSpend{}
	for _, k := range order {
		agents = append(agents, *byAgent[k])
	}

	out := map[string]any{
		"run":    run,
		"mine":   mine,
		"since":  since.UTC().Format(time.RFC3339),
		"agents": agents,
	}
	if !mine {
		out["note"] = "This run was not opened by this client, so this shows only this key's own part of it, and no budget."
	}
	// The run budget, for its owner alone — a run spans keys, and its ceiling is
	// the owner's to see.
	if mine {
		if bud := a.d.Runs.Budget(run); bud > 0 {
			b := map[string]any{"token_budget": bud, "budget_hours": int(limits.BudgetWindow.Hours())}
			if spent, err := a.d.Runs.SpentBy(ctx, run); err == nil {
				b["spent_in_window"] = spent
				b["left"] = max(int64(0), bud-spent)
			}
			out["budget"] = b
		}
	}
	return out, nil
}

// runList is the runs this client has open, each with its budget and spend —
// what an orchestrator reads to find the runs it is driving without having kept
// their tokens.
func (a *Agent) runList(ctx context.Context, _ json.RawMessage) (any, error) {
	c, err := a.self(ctx)
	if err != nil {
		return nil, err
	}
	runs := []map[string]any{}
	for _, r := range a.d.Runs.OwnedBy(c.ID) {
		item := map[string]any{
			"run":          r.Token,
			"token_budget": r.Budget,
			"opened_at":    r.Opened.UTC().Format(time.RFC3339),
		}
		if r.Budget > 0 {
			item["budget_hours"] = int(limits.BudgetWindow.Hours())
			if spent, err := a.d.Runs.SpentBy(ctx, r.Token); err == nil {
				item["spent_in_window"] = spent
				item["left"] = max(int64(0), r.Budget-spent)
			}
		}
		runs = append(runs, item)
	}
	return map[string]any{"runs": runs}, nil
}

// setMode switches a custom client between binding and direct naming; a typed
// client's mode is fixed by its type, and the store refuses the change.
func (a *Agent) setMode(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	var in struct {
		Mode string `json:"mode"`
	}
	if err := decode(args, &in); err != nil {
		return nil, "", "", err
	}
	mode := clients.Mode(strings.TrimSpace(in.Mode))
	if mode != clients.Binding && mode != clients.Direct {
		return nil, "", "", &mcp.ParamsError{Message: "mode is binding or direct"}
	}
	if err := a.d.Store.SetClientMode(ctx, c.ID, mode); err != nil {
		return nil, "", "", refusal(err)
	}
	return map[string]any{"mode": string(mode),
		"note": "Switched. Run config_update so the client's files match."}, "", "", nil
}

// enabledArg decodes {"enabled": bool}, which the preference toggles take, and
// insists the value is present so a missing one is an error, not a silent off.
func enabledArg(args json.RawMessage) (bool, error) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decode(args, &in); err != nil {
		return false, err
	}
	if in.Enabled == nil {
		return false, &mcp.ParamsError{Message: "enabled is required: true or false"}
	}
	return *in.Enabled, nil
}

// setChatNaming toggles whether the gateway names this client's chats.
func (a *Agent) setChatNaming(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	on, err := enabledArg(args)
	if err != nil {
		return nil, "", "", err
	}
	if err := a.d.Store.SetClientNameChats(ctx, c.ID, on); err != nil {
		return nil, "", "", refusal(err)
	}
	return map[string]any{"chat_naming": on}, "", "", nil
}

// setImageFit toggles image-fit for this client.
func (a *Agent) setImageFit(ctx context.Context, c store.Client, args json.RawMessage) (any, string, string, error) {
	on, err := enabledArg(args)
	if err != nil {
		return nil, "", "", err
	}
	if err := a.d.Store.SetClientFitImages(ctx, c.ID, on); err != nil {
		return nil, "", "", refusal(err)
	}
	return map[string]any{"image_fit": on}, "", "", nil
}
