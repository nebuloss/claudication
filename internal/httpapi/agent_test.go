package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"claudication/internal/api"
	"claudication/internal/service/clients"
	"claudication/internal/store"
)

// The MCP server at /mcp, over HTTP as a client reaches it: the handshake,
// the tools, the key check /v1 makes, and the two tiers.

// mcpClient speaks to /mcp with one key, as an MCP client does after
// initialize.
type mcpClient struct {
	t      *testing.T
	url    string
	header string
	value  string
}

func (c mcpClient) post(body string, extra ...string) (int, map[string]any) {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodPost, c.url+"/mcp", strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "claude-code/2.1.308 (sdk-cli)")
	if c.header != "" {
		req.Header.Set(c.header, c.value)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		req.Header.Set(extra[i], extra[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(b) > 0 {
		if err := json.Unmarshal(b, &out); err != nil {
			c.t.Fatalf("%d %s: %v", resp.StatusCode, b, err)
		}
	}
	return resp.StatusCode, out
}

// tool calls one tool and answers its result: the structured content, and
// the text when it is an error.
func (c mcpClient) tool(name, args string, meta ...string) (map[string]any, string, bool) {
	c.t.Helper()
	m := ""
	if len(meta) > 0 {
		m = `,"_meta":` + meta[0]
	}
	var headers []string
	if len(meta) > 1 {
		headers = meta[1:]
	}
	status, out := c.post(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+m+`}}`,
		append([]string{"Mcp-Protocol-Version", "2025-11-25"}, headers...)...)
	if status != http.StatusOK {
		c.t.Fatalf("%s: %d %v", name, status, out)
	}
	if e, ok := out["error"].(map[string]any); ok {
		return nil, e["message"].(string), true
	}
	res := out["result"].(map[string]any)
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	sc, _ := res["structuredContent"].(map[string]any)
	return sc, text, res["isError"] == true
}

func mcpServer(t *testing.T) (*Server, *store.Store, string) {
	t.Helper()
	srv, st, _, _, _, _ := twoUpstreams(t)
	ts := httptest.NewServer(srv.routes(role{gateway: true}))
	t.Cleanup(ts.Close)
	return srv, st, ts.URL
}

// initialize, initialized, tools/list and a tools/call, with the client's
// key as Authorization: Bearer — and as x-api-key, as /v1 takes it.
func TestMCPHandshakeAndTools(t *testing.T) {
	srv, st, url := mcpServer(t)
	c, plain := newClient(t, st, "laptop", "claude-code", nil)
	for _, cl := range []mcpClient{
		{t: t, url: url, header: "Authorization", value: "Bearer " + plain},
		{t: t, url: url, header: "X-Api-Key", value: plain},
	} {
		status, out := cl.post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"claude-code","version":"2.1.308"}}}`)
		res, _ := out["result"].(map[string]any)
		if status != http.StatusOK || res["protocolVersion"] != "2025-11-25" ||
			res["serverInfo"].(map[string]any)["name"] != "claudication" ||
			!strings.Contains(res["instructions"].(string), "/model in Claude Code") {
			t.Fatalf("initialize: %d %v", status, out)
		}
		if status, _ := cl.post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); status != http.StatusAccepted {
			t.Errorf("initialized: %d", status)
		}
		_, out = cl.post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "Mcp-Protocol-Version", "2025-11-25")
		var names []string
		for _, tl := range out["result"].(map[string]any)["tools"].([]any) {
			tool := tl.(map[string]any)
			names = append(names, tool["name"].(string))
			if tool["description"] == "" || tool["inputSchema"].(map[string]any)["type"] != "object" {
				t.Errorf("a tool without a description or a schema: %v", tool)
			}
			if n := tool["name"]; n == "model_bind" && !strings.Contains(tool["description"].(string), "/model in Claude Code and Codex, ctrl+l in crush, /models in opencode") {
				t.Errorf("model_bind does not point at the per-chat pickers: %v", tool["description"])
			}
		}
		if strings.Join(names, ",") != "status,usage,model_list,client,chat_list,agent_list,run_usage,run_list,chat_rename,model_bind,model_add,model_remove,model_mode,config_update,session_budget,run_open,run_budget,run_close,pref_chat_naming,pref_image_fit" {
			t.Errorf("tools: %v", names)
		}
		sc, text, isErr := cl.tool("client", `{}`)
		if isErr || sc["id"] != c.ID || sc["type"] != "claude-code" {
			t.Fatalf("client: %s", text)
		}
		auth, ok := sc["authorization"].([]any)
		if !ok || len(auth) == 0 {
			t.Fatalf("client has no authorization list: %s", text)
		}
		for _, a := range auth {
			if a.(map[string]any)["granted"] != false {
				t.Errorf("a new client already grants a capability: %v", a)
			}
		}
		first := sc["model_names"].([]any)[0].(map[string]any)
		if first["name"] != "large" || first["slot"] != "main" || first["bound_follows"] != "claude:opus" {
			t.Errorf("client's first name: %v", first)
		}
	}

	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}
	sc, text, isErr := cl.tool("model_list", `{}`)
	if isErr {
		t.Fatal(text)
	}
	// By family, the default: each family once, no version, and none no
	// account serves.
	if !strings.Contains(text, `"follows": "openai:sol"`) || strings.Contains(text, "claude:opus") ||
		strings.Contains(text, `"model": "gpt-6.1-sol"`) {
		t.Errorf("list_models is not the client's families:\n%s", text)
	}
	listed := map[string]bool{}
	for _, e := range sc["models"].([]any) {
		m := e.(map[string]any)
		id, _ := m["follows"].(string)
		if id == "" || listed[id] {
			t.Errorf("list_models: a family twice, or an entry with none: %v", m)
		}
		listed[id] = true
		if id == "claude:sonnet" && m["serving"] != "claude-sonnet-5" {
			t.Errorf("claude:sonnet in list_models: %v, want serving claude-sonnet-5", m)
		}
	}

	// Every model: each model once, and no family.
	everyModel(t, srv)
	sc, text, isErr = cl.tool("model_list", `{}`)
	if isErr || !strings.Contains(text, `"model": "gpt-6.1-sol"`) || strings.Contains(text, `"follows":`) {
		t.Errorf("list_models offering every model:\n%s", text)
	}
	listed = map[string]bool{}
	for _, e := range sc["models"].([]any) {
		m := e.(map[string]any)
		id, _ := m["model"].(string)
		if id == "" || listed[id] {
			t.Errorf("list_models: a model twice, or an entry with none: %v", m)
		}
		listed[id] = true
	}
	sc, text, isErr = cl.tool("status", `{}`)
	if isErr || sc["gateway"].(map[string]any)["accepting"] != true || sc["limits"] == nil {
		t.Errorf("status: %s", text)
	}

	// usage: per provider, never an account; since and thresholds checked.
	accts, err := st.ListAccounts(t.Context())
	if err != nil || len(accts) == 0 {
		t.Fatalf("accounts: %v %v", accts, err)
	}
	for _, a := range accts {
		if err := st.SetAccountQuota(t.Context(), a.ID, store.AccountQuota{UpdatedAt: time.Now(), FiveHourUtil: 81,
			SevenDayUtil: 12, FiveHourReset: time.Now().Add(time.Hour), SevenDayReset: time.Now().Add(48 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	sc, text, isErr = cl.tool("usage", `{"since":"2026-01-01T00:00:00Z","used_at":[80],"spent_at":[0]}`)
	if isErr || sc["providers"] == nil || sc["since"] != "2026-01-01T00:00:00Z" || sc["alerts"] == nil {
		t.Errorf("usage: %s", text)
	}
	if strings.Contains(text, "@example.com") || strings.Contains(text, "account_id") {
		t.Errorf("usage names an account:\n%s", text)
	}
	if len(sc["providers"].([]any)) == 0 || !strings.Contains(text, "5-hour window is 81.0% used") {
		t.Errorf("usage lists no provider, or no alert at 81%%:\n%s", text)
	}
	for _, p := range sc["providers"].([]any) {
		w, _ := p.(map[string]any)["seven_day"].(map[string]any)
		if w == nil || w["spent_since_percent"] == nil {
			t.Errorf("a provider without its 7-day window or the since figure: %v", p)
		}
	}
	if _, text, isErr = cl.tool("usage", `{"since":"yesterday"}`); !isErr || !strings.Contains(text, "RFC 3339") {
		t.Errorf("a since that is no time: %v %s", isErr, text)
	}
}

// /mcp is refused as /v1 is: no key and a wrong one 401, a switched-off
// client 403, a switched-off gateway 404 — each as a JSON-RPC error.
func TestMCPRefusesAsV1Does(t *testing.T) {
	srv, st, url := mcpServer(t)
	c, plain := newClient(t, st, "laptop", "crush", nil)
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	expect := func(what string, cl mcpClient, want int) {
		t.Helper()
		status, out := cl.post(init)
		if status != want || out["error"] == nil || out["jsonrpc"] != "2.0" {
			t.Errorf("%s: %d %v, want %d", what, status, out, want)
		}
	}
	expect("no key", mcpClient{t: t, url: url}, http.StatusUnauthorized)
	expect("a wrong key", mcpClient{t: t, url: url, header: "Authorization", value: "Bearer clc_nope"}, http.StatusUnauthorized)
	if err := st.SetClientDisabled(context.Background(), c.ID, true); err != nil {
		t.Fatal(err)
	}
	expect("a disabled client", mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}, http.StatusForbidden)
	if err := st.SetClientDisabled(context.Background(), c.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := srv.serving.Set(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	expect("the gateway off", mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}, http.StatusNotFound)
	if err := srv.serving.Set(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if status, _ := (mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}).post(init); status != http.StatusOK {
		t.Errorf("back on: %d", status)
	}

	// The MCP server's own switch: off, 404 for every client, its agent
	// granted a capability or not, saying where to turn it on; a request
	// with no key is still 401, and /v1 is untouched.
	if err := st.SetClientGrant(context.Background(), c.ID, "models", true); err != nil {
		t.Fatal(err)
	}
	if err := srv.mcp.Set(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}
	expect("the MCP server off", cl, http.StatusNotFound)
	if _, out := cl.post(init); !strings.Contains(fmt.Sprint(out["error"]), "under Settings") {
		t.Errorf("the MCP server off says %v", out["error"])
	}
	expect("the MCP server off, no key", mcpClient{t: t, url: url}, http.StatusUnauthorized)
	if resp, body := send(t, url+"/v1/messages", plain, "Charm Crush/0.9",
		`{"model":"small","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("/v1 with the MCP server off: %d %s", resp.StatusCode, body)
	}
	if err := srv.mcp.Set(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if status, _ := cl.post(init); status != http.StatusOK {
		t.Errorf("the MCP server back on: %d", status)
	}
}

// The write tools refuse until the operator grants the client each capability,
// and every call, refused or not, is in the request log under the client.
// Then a name binds only to what the client may be offered, an added name is
// the client's own and removable where a type's are not, and update_config
// hands back a command that carries no key.
func TestMCPManageTier(t *testing.T) {
	_, st, url := mcpServer(t)
	ctx := context.Background()
	c, plain := newClient(t, st, "laptop", "crush", nil)
	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}

	_, text, isErr := cl.tool("model_bind", `{"name":"large","follows":"claude:sonnet"}`)
	if !isErr || !strings.Contains(text, `not granted "Change its model names"`) {
		t.Fatalf("model_bind without the grant: %v %s", isErr, text)
	}
	if got, _ := st.Client(ctx, c.ID); got.Slots[0].Follows != "claude:opus" {
		t.Errorf("a refused bind changed the slot: %+v", got.Slots[0])
	}
	audit := func() []string {
		t.Helper()
		rows, err := st.DB().Query(`SELECT path, status, kind FROM usage_events WHERE key_id = ? AND path LIKE '/mcp/%' ORDER BY id`, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var path string
			var status, kind int
			if err := rows.Scan(&path, &status, &kind); err != nil {
				t.Fatal(err)
			}
			// A refusal is filed as one (kind 1), a change made as a
			// change (kind 3), which neither refusal counts nor totals take.
			out = append(out, fmt.Sprintf("%s %s %d", path, http.StatusText(status), kind))
		}
		return out
	}
	if got := audit(); len(got) != 1 || got[0] != "/mcp/model_bind Forbidden 1" {
		t.Errorf("the refused call's audit: %v", got)
	}

	for _, ca := range []string{"models", "config"} {
		if err := st.SetClientGrant(ctx, c.ID, ca, true); err != nil {
			t.Fatal(err)
		}
	}
	// Only what the client may be offered: no account lists claude-opus-4.
	if _, text, isErr := cl.tool("model_bind", `{"name":"large","model":"claude-opus-4"}`); !isErr || !strings.Contains(text, "not available to this client") {
		t.Errorf("an unavailable model: %v %s", isErr, text)
	}
	if _, text, isErr := cl.tool("model_bind", `{"name":"large","follows":"claude:opus"}`); !isErr || !strings.Contains(text, "not available") {
		t.Errorf("an unresolved target: %v %s", isErr, text)
	}
	if _, text, isErr := cl.tool("model_bind", `{"name":"nope","model":"claude-sonnet-5"}`); !isErr || !strings.Contains(text, "large, small") {
		t.Errorf("a name the client lacks: %v %s", isErr, text)
	}
	if _, text, isErr := cl.tool("model_bind", `{"name":"large","model":"x","follows":"claude:sonnet"}`); !isErr || !strings.Contains(text, "not both") {
		t.Errorf("both: %v %s", isErr, text)
	}
	// By family, the default: a version is not a name's to pick; the family
	// is, and which version it serves is the gateway's.
	if _, text, isErr := cl.tool("model_bind", `{"name":"large","model":"gpt-6.1-sol"}`); !isErr ||
		!strings.Contains(text, "bound to GPT Sol") {
		t.Errorf("a version where the provider is offered by family: %v %s", isErr, text)
	}
	sc, text, isErr := cl.tool("model_bind", `{"name":"large","follows":"openai:sol"}`)
	if isErr || sc["serving"] != "gpt-6.1-sol" {
		t.Fatalf("bind_model: %s", text)
	}
	if got, _ := st.Client(ctx, c.ID); got.Slots[0].Follows != clients.FollowSol || got.Slots[0].Name != "large" {
		t.Errorf("after bind_model: %+v", got.Slots[0])
	}

	if sc, text, isErr := cl.tool("model_add", `{"name":"deep","follows":"claude:sonnet"}`); isErr || sc["serving"] != "claude-sonnet-5" {
		t.Errorf("add_model: %s", text)
	}
	// With no binding, the admin page's rule: the newest Opus, made whether
	// or not an account serves one yet — none does here.
	if _, text, isErr := cl.tool("model_add", `{"name":"later"}`); isErr {
		t.Errorf("add_model with no binding: %s", text)
	}
	// Found by name: two added in the same millisecond are ordered by their
	// made-up slot ids, which are random.
	if got, _ := st.Client(ctx, c.ID); len(got.Slots) != 4 ||
		got.Slots[slices.IndexFunc(got.Slots, func(s store.ClientSlot) bool { return s.Name == "later" })].Follows != "claude:opus" {
		t.Errorf("the default binding: %+v", got.Slots)
	}
	if _, text, isErr := cl.tool("model_add", `{"name":"nowhere","model":"claude-opus-4"}`); !isErr || !strings.Contains(text, "not available") {
		t.Errorf("add_model with an unavailable model: %v %s", isErr, text)
	}
	if _, text, isErr := cl.tool("model_remove", `{"name":"later"}`); isErr {
		t.Errorf("remove_model: %s", text)
	}
	if _, text, isErr := cl.tool("model_remove", `{"name":"small"}`); !isErr || !strings.Contains(text, "stays") {
		t.Errorf("a type's own name removed: %v %s", isErr, text)
	}
	if _, text, isErr := cl.tool("model_remove", `{"name":"deep"}`); isErr {
		t.Errorf("remove_model: %s", text)
	}
	if got, _ := st.Client(ctx, c.ID); len(got.Slots) != 2 {
		t.Errorf("after remove_model: %+v", got.Slots)
	}

	// update_config: its command holds no key. The client is set up by now:
	// a key that authenticated is one a client was set up with, on /mcp as
	// on /v1, so an agent can always ask for its update.
	if got, _ := st.Client(ctx, c.ID); got.ConfiguredAt == nil {
		t.Error("a call to /mcp did not mark the client set up")
	}
	if _, text, isErr := cl.tool("config_update", `{"platform":"mac"}`); !isErr || !strings.Contains(text, "unix or windows") {
		t.Errorf("a platform it does not know: %v %s", isErr, text)
	}
	// No address recorded for its machine: refused, rather than one read off
	// this request, which behind a proxy can be one the client cannot reach.
	if _, text, isErr := cl.tool("config_update", `{"platform":"unix"}`, `{}`, "X-Forwarded-Proto", "https"); !isErr ||
		!strings.Contains(text, "address this client was set up with") {
		t.Errorf("update_config with no address known: %v %s", isErr, text)
	}
	// The address its last fetched command recorded is the one written.
	if err := st.SetClientBase(ctx, c.ID, url); err != nil {
		t.Fatal(err)
	}
	for platform, want := range map[string]string{"unix": "| sh", "windows": "| iex"} {
		sc, text, isErr := cl.tool("config_update", `{"platform":"`+platform+`"}`)
		if isErr {
			t.Fatalf("update_config: %s", text)
		}
		cmd := sc["command"].(string)
		key, _ := st.Key(ctx, c.ID)
		if !strings.HasSuffix(cmd, want) || !strings.Contains(cmd, url+"/i/") ||
			strings.Contains(text, plain) || strings.Contains(text, store.KeyPrefix+key.Prefix) {
			t.Errorf("update_config %s: %s", platform, text)
		}
		// The command fetches the update, which carries neither.
		token := cmd[strings.Index(cmd, "/i/")+3:]
		token = token[:strings.IndexAny(token, " ")]
		shell := map[string]string{"unix": "sh", "windows": "ps1"}[platform]
		resp, err := http.Get(url + "/i/" + token + "?shell=" + shell)
		if err != nil {
			t.Fatal(err)
		}
		script, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || strings.Contains(string(script), plain) ||
			strings.Contains(string(script), store.KeyPrefix+key.Prefix) ||
			// PowerShell carries the files base64-encoded.
			(platform == "unix" && !strings.Contains(string(script), `"id": "large"`)) {
			t.Errorf("the update script: %d\n%s", resp.StatusCode, script)
		}
	}

	got := audit()
	if len(got) != 17 || got[len(got)-1] != "/mcp/config_update OK 3" || got[1] != "/mcp/model_bind Bad Request 1" ||
		got[6] != "/mcp/model_bind OK 3" {
		t.Errorf("the audit: %v", got)
	}
	// None of it is a request: the client's traffic counts none, and the
	// request log's filters put each where it belongs.
	if use, err := st.KeyUsageOf(ctx, c.ID, time.Now().Add(-time.Hour)); err != nil || use[c.ID].Requests != 0 {
		t.Errorf("the changes counted as requests: %+v %v", use, err)
	}
	for kind, want := range map[string]int{"change": 7, "rejected": 10, "relayed": 0} {
		rows, _, err := st.RecentUsage(ctx, 100, store.UsageCursor{}, store.RequestFilter{KeyIDs: []string{c.ID}, Kinds: []string{kind}})
		if err != nil || len(rows) != want {
			t.Errorf("filter %s: %d rows, want %d (%v)", kind, len(rows), want, err)
		}
	}
}

// name_chat names a chat of this client's, as a manual title, and no other
// client's; chats lists them; a Codex call names its own chat by the session
// it says in _meta.
func TestMCPNameChat(t *testing.T) {
	_, st, url := mcpServer(t)
	ctx := context.Background()
	c, plain := newClient(t, st, "laptop", "codex", nil)
	other, _ := newClient(t, st, "desk", "codex", nil)
	at := time.Now().Add(-time.Minute)
	for _, e := range []store.UsageEvent{
		{At: at, KeyID: c.ID, Path: "/v1/responses", Status: 200, ConversationID: "sess-mine", Model: "gpt-6.1-sol", InputTokens: 10},
		{At: at.Add(time.Second), KeyID: c.ID, Path: "/v1/responses", Status: 200, ConversationID: "sess-codex", Model: "gpt-6.1-sol", InputTokens: 10},
		{At: at, KeyID: other.ID, Path: "/v1/responses", Status: 200, ConversationID: "sess-theirs", Model: "gpt-6.1-sol", InputTokens: 10},
		// A chat both keys sent requests under — the client can put any id on
		// a request of its own — is neither's to name.
		{At: at, KeyID: other.ID, Path: "/v1/responses", Status: 200, ConversationID: "sess-shared", Model: "gpt-6.1-sol", InputTokens: 10},
		{At: at, KeyID: c.ID, Path: "/v1/responses", Status: 200, ConversationID: "sess-shared", Model: "gpt-6.1-sol", InputTokens: 10},
		// A refusal names whatever chat it likes, and proves nothing.
		{At: at, KeyID: c.ID, Path: "/v1/responses", Status: 429, ConversationID: "sess-theirs", Rejected: true},
	} {
		if _, err := st.RecordUsage(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}

	sc, text, isErr := cl.tool("chat_list", `{}`, `{"sessionId":"sess-codex"}`)
	if isErr || sc["current"] != "sess-codex" {
		t.Fatalf("chats: %s", text)
	}
	list := sc["chats"].([]any)
	if len(list) != 3 || list[0].(map[string]any)["id"] != "sess-codex" || list[0].(map[string]any)["current"] != true {
		t.Errorf("chats: %v", list)
	}

	// Renaming needs the chats class; until granted it refuses and names its label.
	if _, text, isErr := cl.tool("chat_rename", `{"chat_id":"sess-mine","title":"x"}`); !isErr || !strings.Contains(text, `not granted "Rename its chats"`) {
		t.Fatalf("chat_rename without the grant: %v %s", isErr, text)
	}
	if err := st.SetClientGrant(ctx, c.ID, "chats", true); err != nil {
		t.Fatal(err)
	}

	if _, text, isErr := cl.tool("chat_rename", `{"chat_id":"sess-mine","title":"  Fix the login bug  "}`); isErr {
		t.Fatalf("chat_rename: %s", text)
	}
	rec, ok, err := st.TitleRecord(ctx, "sess-mine")
	if err != nil || !ok || rec.Title != "Fix the login bug" || !rec.Manual {
		t.Errorf("the title as stored: %+v %v %v", rec, ok, err)
	}
	// The client's own naming does not overwrite it.
	if err := st.SetClientTitle(ctx, "sess-mine", "something else", "m"); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := st.TitleRecord(ctx, "sess-mine"); rec.Title != "Fix the login bug" {
		t.Errorf("the client's title replaced the agent's: %q", rec.Title)
	}
	for _, id := range []string{"sess-theirs", "sess-nobody", "sess-shared"} {
		if _, text, isErr := cl.tool("chat_rename", `{"chat_id":"`+id+`","title":"mine now"}`); !isErr || !strings.Contains(text, "no chat") {
			t.Errorf("%s: %v %s", id, isErr, text)
		}
		if _, ok, _ := st.TitleRecord(ctx, id); ok {
			t.Errorf("%s was named", id)
		}
	}
	// No id: the chat the call says it comes from, or a refusal asking for one.
	if _, text, isErr := cl.tool("chat_rename", `{"title":"Codex's own"}`, `{"sessionId":"sess-codex","threadId":"t"}`); isErr {
		t.Errorf("name_chat by _meta: %s", text)
	}
	if rec, _, _ := st.TitleRecord(ctx, "sess-codex"); rec.Title != "Codex's own" || !rec.Manual {
		t.Errorf("the session's chat: %+v", rec)
	}
	if _, text, isErr := cl.tool("chat_rename", `{"title":"where"}`); !isErr || !strings.Contains(text, "give chat_id") {
		t.Errorf("no chat said: %v %s", isErr, text)
	}
	if _, text, isErr := cl.tool("chat_rename", `{"chat_id":"sess-mine","title":"   "}`); !isErr || !strings.Contains(text, "empty") {
		t.Errorf("an empty title: %v %s", isErr, text)
	}
}

// agents lists this client's sessions most recent first, each broken down by
// model, with the shared per-key budget reported once.
func TestMCPAgents(t *testing.T) {
	_, st, url := mcpServer(t)
	ctx := context.Background()
	c, plain := newClient(t, st, "orch", "claude-code", nil)
	older := time.Now().Add(-10 * time.Minute)
	newer := time.Now().Add(-time.Minute)
	for _, e := range []store.UsageEvent{
		// sess-b: older, one model.
		{At: older, KeyID: c.ID, Path: "/v1/messages", Status: 200, ConversationID: "sess-b",
			Model: "claude-opus-5-6", InputTokens: 40, OutputTokens: 20},
		// sess-a: newer, two models, with cache and reasoning.
		{At: newer, KeyID: c.ID, Path: "/v1/messages", Status: 200, ConversationID: "sess-a",
			Model: "claude-opus-5-6", InputTokens: 100, OutputTokens: 50, CacheReadTokens: 1000, ReasoningTokens: 20},
		{At: newer.Add(time.Second), KeyID: c.ID, Path: "/v1/messages", Status: 200, ConversationID: "sess-a",
			Model: "claude-haiku-5-5", InputTokens: 10, OutputTokens: 5},
	} {
		if _, err := st.RecordUsage(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}

	sc, text, isErr := cl.tool("agent_list", `{}`)
	if isErr {
		t.Fatalf("agents: %s", text)
	}
	list := sc["agents"].([]any)
	if len(list) != 2 {
		t.Fatalf("agents: want 2, got %d: %v", len(list), list)
	}
	a0 := list[0].(map[string]any)
	if a0["chat_id"] != "sess-a" {
		t.Errorf("most recent first: %v", a0["chat_id"])
	}
	if tot := a0["tokens"].(map[string]any)["total"].(float64); tot != 1165 {
		t.Errorf("sess-a total tokens: want 1165, got %v", tot)
	}
	byModel := a0["by_model"].([]any)
	if len(byModel) != 2 {
		t.Fatalf("sess-a by_model: %v", byModel)
	}
	// Heaviest by tokens first: opus (1150) before haiku (15).
	opus := byModel[0].(map[string]any)
	ot := opus["tokens"].(map[string]any)
	if opus["model"] != "claude-opus-5-6" || ot["total"].(float64) != 1150 ||
		ot["cache"].(float64) != 1000 || ot["reasoning"].(float64) != 20 {
		t.Errorf("sess-a heaviest model: %v %v", opus["model"], ot)
	}
	a1 := list[1].(map[string]any)
	if a1["chat_id"] != "sess-b" || a1["tokens"].(map[string]any)["total"].(float64) != 60 {
		t.Errorf("sess-b: %v", a1)
	}
	// The shared ceiling, read once: every counted token on the key.
	if window := sc["key"].(map[string]any)["tokens_in_budget_window"].(float64); window != 1225 {
		t.Errorf("key budget window: want 1225, got %v", window)
	}

	// chat_id narrows to one session.
	sc, text, isErr = cl.tool("agent_list", `{"chat_id":"sess-b"}`)
	if isErr {
		t.Fatalf("agents chat_id: %s", text)
	}
	if one := sc["agents"].([]any); len(one) != 1 || one[0].(map[string]any)["chat_id"] != "sess-b" {
		t.Errorf("chat_id filter: %v", one)
	}
	// An unknown session is refused, not answered empty.
	if _, text, isErr := cl.tool("agent_list", `{"chat_id":"sess-nope"}`); !isErr || !strings.Contains(text, "no session") {
		t.Errorf("unknown chat_id: %v %s", isErr, text)
	}
	// A bad since is a params error.
	if _, text, isErr := cl.tool("agent_list", `{"since":"yesterday"}`); !isErr || !strings.Contains(text, "RFC 3339") {
		t.Errorf("bad since: %v %s", isErr, text)
	}
}

// set_session_budget puts a ceiling on one session, gated by the Budgets
// capability; the gateway then refuses that session's requests over it, not
// another's, and the agents tool shows the budget and what is left.
func TestMCPSessionBudget(t *testing.T) {
	srv, st, url := mcpServer(t)
	ctx := context.Background()
	if err := srv.serving.Set(ctx, true); err != nil {
		t.Fatal(err)
	}
	c, plain := newClient(t, st, "orch", "crush", nil)
	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}

	// The Spend class gates it: ungranted, it refuses and says so.
	if _, text, isErr := cl.tool("session_budget", `{"chat_id":"sess-x","tokens":1000}`); !isErr || !strings.Contains(text, `not granted "Limit its spending"`) {
		t.Fatalf("set_session_budget without the grant: %v %s", isErr, text)
	}
	if err := st.SetClientGrant(ctx, c.ID, "spend", true); err != nil {
		t.Fatal(err)
	}

	// Spend 1200 on sess-x inside the window, before the budget is set so the
	// first enforced request reads the spend fresh.
	if _, err := st.RecordUsage(ctx, store.UsageEvent{
		At: time.Now().Add(-time.Hour), KeyID: c.ID, KeyName: "orch",
		Model: "claude-haiku-4-5", Path: "/v1/messages", Status: 200,
		ConversationID: "sess-x", InputTokens: 1200,
	}); err != nil {
		t.Fatal(err)
	}
	if sc, text, isErr := cl.tool("session_budget", `{"chat_id":"sess-x","tokens":1000}`); isErr || sc["token_budget"].(float64) != 1000 {
		t.Fatalf("set_session_budget: %v %s", sc, text)
	}

	body := `{"model":"small","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
	// Over its budget: refused 429 with a Retry-After, before any upstream.
	resp, text := send(t, url+"/v1/messages", plain, "Charm Crush/0.9", body, map[string]string{"X-Session-Id": "sess-x"})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over-budget session: status %d, want 429: %s", resp.StatusCode, text)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After on the session refusal")
	}
	// A different session of the same key has no budget of its own and is not
	// refused for one.
	if other, _ := send(t, url+"/v1/messages", plain, "Charm Crush/0.9", body, map[string]string{"X-Session-Id": "sess-y"}); other.StatusCode == http.StatusTooManyRequests {
		t.Error("a session with no budget was refused")
	}

	// The agents tool shows sess-x's budget and that nothing is left.
	sc, agText, isErr := cl.tool("agent_list", `{}`)
	if isErr {
		t.Fatalf("agents: %s", agText)
	}
	var sx map[string]any
	for _, a := range sc["agents"].([]any) {
		if m := a.(map[string]any); m["chat_id"] == "sess-x" {
			sx = m
		}
	}
	if sx == nil || sx["budget"] == nil {
		t.Fatalf("agents did not show sess-x's budget: %v", sc["agents"])
	}
	if bud := sx["budget"].(map[string]any); bud["token_budget"].(float64) != 1000 || bud["left"].(float64) != 0 {
		t.Errorf("sess-x budget readout: %v", bud)
	}

	// Clearing it lets sess-x through again (not 429 for its budget).
	if _, text, isErr := cl.tool("session_budget", `{"chat_id":"sess-x","tokens":0}`); isErr {
		t.Fatalf("clear: %s", text)
	}
	if after, _ := send(t, url+"/v1/messages", plain, "Charm Crush/0.9", body, map[string]string{"X-Session-Id": "sess-x"}); after.StatusCode == http.StatusTooManyRequests {
		t.Error("a cleared session budget still refused")
	}

	// tokens is required, and a negative budget is rejected.
	if _, _, isErr := cl.tool("session_budget", `{"chat_id":"sess-x"}`); !isErr {
		t.Error("set_session_budget without tokens was accepted")
	}
	if _, _, isErr := cl.tool("session_budget", `{"chat_id":"sess-x","tokens":-5}`); !isErr {
		t.Error("a negative budget was accepted")
	}
}

// open_run mints a run a whole fleet carries across keys; the gateway sums and
// gates it there, run_usage reads it, and close_run ends it — all gated by the
// Spend class, granted apart from the others.
func TestMCPRun(t *testing.T) {
	srv, st, url := mcpServer(t)
	ctx := context.Background()
	if err := srv.serving.Set(ctx, true); err != nil {
		t.Fatal(err)
	}
	orch, orchKey := newClient(t, st, "orch", "crush", nil)
	peer, peerKey := newClient(t, st, "peer", "crush", nil)
	oc := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + orchKey}
	pc := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + peerKey}

	// The Spend class gates open_run: ungranted, it refuses.
	if _, text, isErr := oc.tool("run_open", `{"tokens":1000}`); !isErr || !strings.Contains(text, `not granted "Limit its spending"`) {
		t.Fatalf("open_run without the grant: %v %s", isErr, text)
	}
	// Another capability is a different grant: granting Models alone does not
	// unlock budgeting — the whole point of a capability per thing.
	if err := st.SetClientGrant(ctx, orch.ID, "models", true); err != nil {
		t.Fatal(err)
	}
	if _, text, isErr := oc.tool("run_open", `{"tokens":1000}`); !isErr || !strings.Contains(text, `not granted "Limit its spending"`) {
		t.Fatalf("open_run with only Models granted: %v %s", isErr, text)
	}
	if err := st.SetClientGrant(ctx, orch.ID, "spend", true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetClientGrant(ctx, peer.ID, "spend", true); err != nil {
		t.Fatal(err)
	}

	// Open a run with a 1000-token budget; it returns a minted token.
	sc, text, isErr := oc.tool("run_open", `{"tokens":1000}`)
	if isErr || sc["token_budget"].(float64) != 1000 {
		t.Fatalf("open_run: %v %s", sc, text)
	}
	token, _ := sc["run"].(string)
	if !strings.HasPrefix(token, "run_") {
		t.Fatalf("open_run returned no run token: %v", sc)
	}

	// The fleet spends 700 under the orchestrator's key and 500 under the peer's,
	// both carrying the run, both in the window: 1200 over the 1000 budget.
	spendRun := func(keyID, name, agent string, tokens int) {
		if _, err := st.RecordUsage(ctx, store.UsageEvent{
			At: time.Now().Add(-time.Hour), KeyID: keyID, KeyName: name,
			Model: "claude-haiku-4-5", Path: "/v1/messages", Status: 200,
			RunID: token, RunAgent: agent, InputTokens: tokens,
		}); err != nil {
			t.Fatal(err)
		}
	}
	spendRun(orch.ID, "orch", "lead", 700)
	spendRun(peer.ID, "peer", "worker", 500)

	body := `{"model":"small","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
	// The peer's own request, carrying the run, is refused for the run's sake —
	// a different key gated by a run it did not open. 429 with a Retry-After.
	resp, rtext := send(t, url+"/v1/messages", peerKey, "Charm Crush/0.9", body, map[string]string{api.HeaderRun: token})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over-budget run: status %d, want 429: %s", resp.StatusCode, rtext)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After on the run refusal")
	}
	// A request with no run, or an unknown token, is not gated for a run.
	if r2, _ := send(t, url+"/v1/messages", peerKey, "Charm Crush/0.9", body, nil); r2.StatusCode == http.StatusTooManyRequests {
		t.Error("a request with no run was refused for one")
	}
	if r3, _ := send(t, url+"/v1/messages", peerKey, "Charm Crush/0.9", body, map[string]string{api.HeaderRun: "run_forged"}); r3.StatusCode == http.StatusTooManyRequests {
		t.Error("a request carrying a forged run token was gated by a run")
	}
	// A W3C traceparent groups but never gates: not a mint, so no budget bites.
	tp := "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	if r4, _ := send(t, url+"/v1/messages", peerKey, "Charm Crush/0.9", body, map[string]string{"traceparent": tp}); r4.StatusCode == http.StatusTooManyRequests {
		t.Error("a traceparent request was gated, though a trace id is not a mint")
	}

	// The owner sees the whole run across both keys, with its budget spent out.
	sc, text, isErr = oc.tool("run_usage", `{"run":"`+token+`"}`)
	if isErr {
		t.Fatalf("run_usage (owner): %s", text)
	}
	if sc["mine"] != true {
		t.Errorf("owner run_usage mine = %v, want true", sc["mine"])
	}
	agents := map[string]bool{}
	for _, a := range sc["agents"].([]any) {
		agents[a.(map[string]any)["agent"].(string)] = true
	}
	if !agents["lead"] || !agents["worker"] {
		t.Errorf("owner run_usage agents = %v, want lead and worker", agents)
	}
	if bud, ok := sc["budget"].(map[string]any); !ok || bud["token_budget"].(float64) != 1000 || bud["left"].(float64) != 0 {
		t.Errorf("owner run_usage budget = %v", sc["budget"])
	}

	// A peer passing the token sees only its own part, and no budget.
	sc, text, isErr = pc.tool("run_usage", `{"run":"`+token+`"}`)
	if isErr {
		t.Fatalf("run_usage (peer): %s", text)
	}
	if sc["mine"] != false || sc["budget"] != nil {
		t.Errorf("peer run_usage mine/budget = %v / %v", sc["mine"], sc["budget"])
	}
	for _, a := range sc["agents"].([]any) {
		if a.(map[string]any)["agent"] != "worker" {
			t.Errorf("peer run_usage shows an agent not its own: %v", a)
		}
	}

	// A peer cannot budget a run it did not open, even with Budgets granted.
	if _, ptext, isErr := pc.tool("run_budget", `{"run":"`+token+`","tokens":1}`); !isErr || !strings.Contains(ptext, "no open run of yours") {
		t.Errorf("peer set_run_budget: %v %s", isErr, ptext)
	}

	// Closing the run stops the gate: the peer's request, same token, goes through.
	if _, ctext, isErr := oc.tool("run_close", `{"run":"`+token+`"}`); isErr {
		t.Fatalf("close_run: %s", ctext)
	}
	if r5, _ := send(t, url+"/v1/messages", peerKey, "Charm Crush/0.9", body, map[string]string{api.HeaderRun: token}); r5.StatusCode == http.StatusTooManyRequests {
		t.Error("a closed run still gated a request")
	}
}

// A custom client has no type to say which header names its chats, so a call
// is read as /v1 reads an unknown client's: every dialect's header.
func TestMCPCustomClientsChat(t *testing.T) {
	_, st, url := mcpServer(t)
	ctx := context.Background()
	c, plain := newClient(t, st, "sdk", "custom", nil)
	if _, err := st.RecordUsage(ctx, store.UsageEvent{At: time.Now(), KeyID: c.ID, Path: "/v1/messages", Status: 200,
		ConversationID: "ses_sdk1", Model: "claude-sonnet-5", InputTokens: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetClientGrant(ctx, c.ID, "chats", true); err != nil {
		t.Fatal(err)
	}
	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}
	if _, text, isErr := cl.tool("chat_rename", `{"title":"From the SDK"}`, `{}`, "X-Session-Id", "ses_sdk1"); isErr {
		t.Fatalf("chat_rename by the header: %s", text)
	}
	if rec, _, _ := st.TitleRecord(ctx, "ses_sdk1"); rec.Title != "From the SDK" {
		t.Errorf("the chat: %+v", rec)
	}
}

// model_mode, the preference toggles and run_list: each write gated by its
// class, model_mode only for a custom client, the toggles persisted on the
// client, and run_list returning the runs this client opened.
func TestMCPClientSettingsAndRuns(t *testing.T) {
	_, st, url := mcpServer(t)
	ctx := context.Background()

	// A typed client: model_mode is refused whatever the grant, its mode being
	// its type's, not the agent's to change.
	typed, typedKey := newClient(t, st, "crush-box", "crush", nil)
	tc := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + typedKey}
	if _, text, isErr := tc.tool("model_mode", `{"mode":"direct"}`); !isErr || !strings.Contains(text, `not granted "Change its model names"`) {
		t.Fatalf("model_mode without the grant: %v %s", isErr, text)
	}
	if err := st.SetClientGrant(ctx, typed.ID, "models", true); err != nil {
		t.Fatal(err)
	}
	if _, text, isErr := tc.tool("model_mode", `{"mode":"direct"}`); !isErr || !strings.Contains(text, "set by its type") {
		t.Fatalf("model_mode on a typed client: %v %s", isErr, text)
	}

	// A custom client: model_mode switches binding↔direct and the store keeps it.
	c, plain := newClient(t, st, "sdk", "custom", nil)
	cl := mcpClient{t: t, url: url, header: "Authorization", value: "Bearer " + plain}
	for _, ca := range []string{"models", "prefs", "spend"} {
		if err := st.SetClientGrant(ctx, c.ID, ca, true); err != nil {
			t.Fatal(err)
		}
	}
	if sc, text, isErr := cl.tool("model_mode", `{"mode":"direct"}`); isErr || sc["mode"] != "direct" {
		t.Fatalf("model_mode direct: %v %s", sc, text)
	}
	if got, _ := st.Client(ctx, c.ID); got.Mode != clients.Direct {
		t.Errorf("mode not switched in the store: %q", got.Mode)
	}
	if _, _, isErr := cl.tool("model_mode", `{"mode":"sideways"}`); !isErr {
		t.Error("an unknown mode was accepted")
	}

	// The preference toggles (Preferences), persisted on the client.
	if _, text, isErr := cl.tool("pref_image_fit", `{"enabled":true}`); isErr {
		t.Fatalf("pref_image_fit: %s", text)
	}
	if _, text, isErr := cl.tool("pref_chat_naming", `{"enabled":false}`); isErr {
		t.Fatalf("pref_chat_naming: %s", text)
	}
	if got, _ := st.Client(ctx, c.ID); !got.FitImages || got.NameChats {
		t.Errorf("preferences not persisted: fit=%v name=%v", got.FitImages, got.NameChats)
	}
	// enabled is required: a missing value is an error, not a silent off.
	if _, _, isErr := cl.tool("pref_image_fit", `{}`); !isErr {
		t.Error("pref_image_fit with no enabled was accepted")
	}

	// run_list is a free read: the runs this client opened, with the budgeted
	// one's ceiling and the ungated one at zero.
	if _, _, isErr := cl.tool("run_open", `{"tokens":500}`); isErr {
		t.Fatal("run_open with a budget")
	}
	if _, _, isErr := cl.tool("run_open", `{}`); isErr {
		t.Fatal("run_open with no budget")
	}
	sc, text, isErr := cl.tool("run_list", `{}`)
	if isErr {
		t.Fatalf("run_list: %s", text)
	}
	runs := sc["runs"].([]any)
	if len(runs) != 2 {
		t.Fatalf("run_list returned %d runs, want 2: %v", len(runs), runs)
	}
	var budgeted bool
	for _, r := range runs {
		m := r.(map[string]any)
		if !strings.HasPrefix(m["run"].(string), "run_") {
			t.Errorf("a run without a minted token: %v", m)
		}
		if m["token_budget"].(float64) == 500 {
			budgeted = true
		}
	}
	if !budgeted {
		t.Errorf("run_list did not report the 500-token budget: %v", runs)
	}
}

// The admin MCP server on /admin/mcp: behind the same RequireAdmin as every
// other admin route (no session, 401 before the server is reached), its read
// tools answering over the admin session rather than a client key. It shares
// the combined listener with the client MCP on /mcp without colliding.
func TestAdminMCP(t *testing.T) {
	srv, st, _, _, _, _ := twoUpstreams(t)
	base, ck := adminAPI(t, srv)
	c, _ := newClient(t, st, "laptop", "claude-code", nil)

	post := func(body string, cookie *http.Cookie) (int, map[string]any) {
		t.Helper()
		status, b := call(t, base, http.MethodPost, "/admin/mcp", body, cookie)
		var out map[string]any
		if len(b) > 0 {
			if err := json.Unmarshal(b, &out); err != nil {
				t.Fatalf("%d %s: %v", status, b, err)
			}
		}
		return status, out
	}

	// No admin session: RequireAdmin refuses before the MCP server is reached.
	if status, _ := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, nil); status != http.StatusUnauthorized {
		t.Fatalf("admin MCP with no session: %d", status)
	}

	// With the session: the handshake, then the read-only catalogue.
	if status, out := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, ck); status != http.StatusOK || out["result"] == nil {
		t.Fatalf("admin MCP initialize: %d %v", status, out)
	}
	status, out := post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, ck)
	if status != http.StatusOK {
		t.Fatalf("tools/list: %d %v", status, out)
	}
	var names []string
	for _, tl := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "gateway_status,client_list,client_show,account_list" {
		t.Errorf("admin tools: %v", names)
	}

	// gateway_status answers the switches and counts.
	status, out = post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"gateway_status","arguments":{}}}`, ck)
	if status != http.StatusOK {
		t.Fatalf("gateway_status: %d %v", status, out)
	}
	sc := out["result"].(map[string]any)["structuredContent"].(map[string]any)
	if sc["gateway_enabled"] == nil || sc["clients"].(float64) < 1 {
		t.Errorf("gateway_status: %v", sc)
	}

	// client_list sees the client by id — an admin surface, not scoped to one.
	status, out = post(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"client_list","arguments":{}}}`, ck)
	if status != http.StatusOK {
		t.Fatalf("client_list: %d %v", status, out)
	}
	var found bool
	for _, cl := range out["result"].(map[string]any)["structuredContent"].(map[string]any)["clients"].([]any) {
		if cl.(map[string]any)["id"] == c.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("client_list did not list %s", c.ID)
	}

	// client_show refuses an unknown id as a tool error, not a transport one.
	status, out = post(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"client_show","arguments":{"client_id":"nope"}}}`, ck)
	if status != http.StatusOK || out["result"].(map[string]any)["isError"] != true {
		t.Errorf("client_show of an unknown id: %d %v", status, out)
	}
}

// The admin side: the MCP authorization on the client's page — a capability
// granted and reported, an unknown one and a malformed body refused — and the
// files the page shows, which register the MCP server with the client's own key
// or the variable it is in.
func TestMCPAdminSwitchAndFiles(t *testing.T) {
	srv, st, _, _, _, _ := twoUpstreams(t)
	base, ck := adminAPI(t, srv)
	c, _ := newClient(t, st, "laptop", "opencode", nil)
	type cap struct {
		Key     string `json:"key"`
		Label   string `json:"label"`
		Granted bool   `json:"granted"`
	}
	type page struct {
		Client struct {
			Authorization []cap `json:"authorization"`
		} `json:"client"`
	}
	granted := func(body []byte, key string) (cap, bool) {
		t.Helper()
		for _, ca := range decode[page](t, body).Client.Authorization {
			if ca.Key == key {
				return ca, true
			}
		}
		return cap{}, false
	}
	_, body := call(t, base, http.MethodGet, "/admin/clients/"+c.ID, "", ck)
	if ca, ok := granted(body, "models"); !ok || ca.Label != "Change its model names" || ca.Granted {
		t.Errorf("a new client's authorization: %+v (found %v)", ca, ok)
	}
	status, body := call(t, base, http.MethodPost, "/admin/clients/"+c.ID+"/grant", `{"capability":"models","enabled":true}`, ck)
	if ca, _ := granted(body, "models"); status != http.StatusOK || !ca.Granted {
		t.Fatalf("grant on: %d %s", status, body)
	}
	if k, _ := st.Key(context.Background(), c.ID); !k.MayAgent("models") {
		t.Error("the key does not carry the grant")
	}
	if status, _ := call(t, base, http.MethodPost, "/admin/clients/"+c.ID+"/grant", `{"enabled":true}`, ck); status != http.StatusBadRequest {
		t.Errorf("no capability: %d", status)
	}
	if status, _ := call(t, base, http.MethodPost, "/admin/clients/"+c.ID+"/grant", `{"capability":"nope","enabled":true}`, ck); status != http.StatusBadRequest {
		t.Errorf("an unknown capability: %d", status)
	}

	status, body = call(t, base, http.MethodGet, "/admin/clients/"+c.ID+"/files?base=https://gw.example/", "", ck)
	files := decode[struct {
		Files []struct{ Label, Filename, Lang, Body string }
	}](t, body).Files
	if status != http.StatusOK || len(files) != 1 || files[0].Filename != "opencode.jsonc" ||
		!strings.Contains(files[0].Body, `"url": "https://gw.example/mcp"`) || !strings.Contains(files[0].Body, `"Authorization": "Bearer clc_..."`) {
		t.Errorf("files: %d %s", status, body)
	}
	if status, _ := call(t, base, http.MethodGet, "/admin/clients/"+c.ID+"/files?base=nope", "", ck); status != http.StatusBadRequest {
		t.Errorf("a bad base: %d", status)
	}
	custom, _ := newClient(t, st, "sdk", "custom", nil)
	if status, body := call(t, base, http.MethodGet, "/admin/clients/"+custom.ID+"/files?base=https://gw.example", "", ck); status != http.StatusOK ||
		!strings.Contains(string(body), `"files":[]`) {
		t.Errorf("a custom client's files: %d %s", status, body)
	}
}
