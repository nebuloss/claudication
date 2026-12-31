package admin

// The admin MCP server: the admin interface's operations as MCP tools, for an
// agent that administers the gateway rather than one running inside a client.
//
// It is the admin site's own MCP, as /mcp on the relay is the client site's
// (internal/httpapi/agent). The gateway already splits into two listeners — a
// public relay port and an admin port (admin-listen) — so the two never share a
// credential: the client MCP takes a client key, this one takes exactly what
// reaches the rest of the admin interface. It is mounted behind the same
// RequireAdmin as every other admin route, so an MCP client authenticates with
// the admin session (the cookie a password or a login-url link opens, sent as a
// header); a non-browser client sends no Origin, so RequireAdmin's cross-site
// check passes it. No new credential, and no per-class grants like the client
// MCP's — reaching the admin interface at all is the authorization, because an
// admin session is already fully trusted.
//
// Path is /admin/mcp, not /mcp: in the default single-listener setup the relay
// listener serves both roles, where a bare /mcp would be the client MCP's.
// /admin/mcp is collision-free in both the split and combined topologies.
//
// docs/design-mcp.md is the design; the write tools (clients, accounts,
// switches) follow the reads shipped here.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"claudication/internal/httpapi/httpx"
	"claudication/internal/mcp"
	"claudication/internal/store"
	"claudication/internal/version"
)

// adminMCPPath is where the admin MCP server answers on the admin listener.
const adminMCPPath = "/admin/mcp"

// mcpServer builds the admin MCP server once, at construction: its tools read
// and (later) change the gateway through the same store and services the admin
// handlers use, so a tool and its screen never drift.
func (s *Admin) mcpServer() *mcp.Server {
	return &mcp.Server{
		Name: "claudication-admin", Title: "Claudication gateway (admin)", Version: version.Version,
		Instructions: adminMCPInstructions,
		Tools:        s.adminTools(),
		Failed: func(ctx context.Context, tool string, err error) {
			s.log.Error("admin mcp tool failed", "tool", tool, "err", err,
				"request_id", httpx.RequestID(ctx))
		},
	}
}

const adminMCPInstructions = `These tools administer the claudication gateway: its clients, its upstream accounts, its switches and its usage — the admin interface an operator uses, as tools. You reached this server through the admin port, so you hold a fully trusted admin credential: there are no per-tool grants, unlike the client MCP on the relay. "tools/list" is the catalogue.

Read first: "gateway_status" is the switches and the counts; "client_list" and "account_list" are what the gateway serves and serves from; "usage_overview" is the traffic across every client. Names are domain_verb, so a name states what it touches.`

// adminTools is the admin MCP catalogue. Reads only, for now; the writes that
// create clients, connect accounts and flip switches follow (docs/design-mcp.md).
func (s *Admin) adminTools() []mcp.Tool {
	return []mcp.Tool{
		{
			Name: "gateway_status", Title: "The gateway at a glance", ReadOnly: true,
			Description: "The gateway's switches — whether it is serving client traffic (gateway_enabled), its " +
				"client MCP server (mcp_enabled) and its own model checks (model_checks_enabled) — and the counts: how " +
				"many clients it has, how many upstream accounts, and how many of those are serving a request's provider " +
				"now. Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        s.mcpGatewayStatus,
		},
		{
			Name: "client_list", Title: "Every client", ReadOnly: true,
			Description: "Every client the gateway serves, each as its admin page shows it: its id, name, type, API, " +
				"mode, model names and what each serves, its limits and switches, and its MCP authorization. Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        s.mcpClientList,
		},
		{
			Name: "client_show", Title: "One client", ReadOnly: true,
			Description: "One client in full, by its id (from client_list): the same detail client_list gives for each, " +
				"for the one named. Changes nothing.",
			InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "client_id": {"type": "string", "description": "The client's id, from client_list."}
  },
  "required": ["client_id"],
  "additionalProperties": false
}`),
			Call: s.mcpClientShow,
		},
		{
			Name: "account_list", Title: "Every upstream account", ReadOnly: true,
			Description: "Every upstream account connected to the gateway, each as the Accounts screen shows it: its id, " +
				"provider, name, whether it is serving its provider's next request or sitting out a cooldown, its open " +
				"requests, and what this gateway put through it in the usage window. Changes nothing.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
			Call:        s.mcpAccountList,
		},
	}
}

// mcpDecode reads a tool's arguments, refusing unknown fields as the invalid-
// params error the specification names, as the client MCP's decode does.
func mcpDecode(args json.RawMessage, into any) error {
	if len(args) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(args)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return &mcp.ParamsError{Message: err.Error()}
	}
	return nil
}

func (s *Admin) mcpGatewayStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	clients, err := s.store.Clients(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	status, err := s.poolStatus(ctx)
	if err != nil {
		return nil, err
	}
	serving := 0
	for _, a := range accounts {
		if status.Serving[a.ID] {
			serving++
		}
	}
	return map[string]any{
		"gateway_enabled":      s.serving.On(),
		"mcp_enabled":          s.mcp.On(),
		"model_checks_enabled": s.modelChecks.On(),
		"clients":              len(clients),
		"accounts":             len(accounts),
		"accounts_serving":     serving,
		"version":              version.Version,
	}, nil
}

func (s *Admin) mcpClientList(ctx context.Context, _ json.RawMessage) (any, error) {
	all, err := s.store.Clients(ctx)
	if err != nil {
		return nil, err
	}
	stats := s.keyStats(ctx)
	out := make([]ClientJSON, 0, len(all))
	for _, c := range all {
		out = append(out, s.clientJSON(ctx, c, stats.of(s, c.APIKey)))
	}
	return map[string]any{"clients": out}, nil
}

func (s *Admin) mcpClientShow(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"client_id"`
	}
	if err := mcpDecode(args, &in); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return nil, &mcp.ParamsError{Message: "client_id is required: an id from client_list"}
	}
	c, err := s.store.Client(ctx, id)
	if errors.Is(err, store.ErrClientNotFound) {
		return nil, mcp.Refuse("no client " + id + "; client_list lists them")
	}
	if err != nil {
		return nil, err
	}
	return s.clientJSON(ctx, c, s.keyStats(ctx, c.ID).of(s, c.APIKey)), nil
}

func (s *Admin) mcpAccountList(ctx context.Context, _ json.RawMessage) (any, error) {
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	usage, err := s.store.AccountUsage(ctx, time.Now().Add(-s.cfg.Usage.Window()))
	if err != nil {
		usage = map[string]store.UsageBucket{}
	}
	status, err := s.poolStatus(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]AccountJSON, 0, len(accounts))
	for i, a := range accounts {
		j := s.accountJSON(a)
		j.Position = i
		if u, ok := usage[a.ID]; ok {
			j.Requests = u.Requests
			j.Tokens = u.InputTokens + u.OutputTokens + u.CacheTokens
		}
		j.Serving = status.Serving[a.ID]
		if until, ok := status.Cooling[a.ID]; ok {
			j.CoolingUntil = until.UTC().Format(time.RFC3339)
		}
		j.InFlight = status.InFlight[a.ID]
		out = append(out, j)
	}
	return map[string]any{"accounts": out}, nil
}
