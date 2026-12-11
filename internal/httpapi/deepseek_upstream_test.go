package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"claudication/internal/store"
)

// The fourth upstream, end to end: a DeepSeek key added through the admin
// API, and requests from Claude Code and from Codex routed to it by the
// model their slot names. A stub stands in for DeepSeek, answering in the
// shapes its documentation gives (internal/provider/deepseek); nothing
// leaves the process.

// deepseekStream is a streamed turn saying "hi", with a cache hit.
const deepseekStream = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"deepseek-flash","content":[],"usage":{"input_tokens":30,"cache_read_input_tokens":200,"cache_creation_input_tokens":0,"output_tokens":0}}}` + "\n\n" +
	": keep-alive\n\n" +
	"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
	"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
	"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
	"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":30,"cache_read_input_tokens":200,"output_tokens":3}}` + "\n\n" +
	"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"

const deepseekKey = "sk-deepseek-test-0001"

// fakeDeepSeekAccount is api.deepseek.com's account endpoints, as the admin
// API and the poller reach them through the gateway's own client.
type fakeDeepSeekAccount struct {
	mu        sync.Mutex
	balances  int
	keysAsked []string
}

func (f *fakeDeepSeekAccount) install(srv *Server) {
	srv.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		rec := httptest.NewRecorder()
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.Host + r.URL.Path {
		case "api.deepseek.com/user/balance":
			f.balances++
			f.keysAsked = append(f.keysAsked, key)
			if !strings.HasPrefix(key, "sk-deepseek-") {
				rec.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(rec, `{"error":{"message":"Authentication Fails","type":"authentication_error"}}`)
				break
			}
			_, _ = io.WriteString(rec, `{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"7.50","granted_balance":"0.00","topped_up_balance":"7.50"}]}`)
		case "api.deepseek.com/models":
			_, _ = io.WriteString(rec, `{"object":"list","data":[{"id":"deepseek-flash","name":"DeepSeek-V4.1-Flash","context_window":1048576},{"id":"deepseek-v4-pro","name":"DeepSeek-V4-Pro","context_window":1048576}]}`)
		default:
			rec.WriteHeader(http.StatusNotFound)
		}
		return rec.Result(), nil
	})
}

func deepseekUpstream(t *testing.T) (*Server, *store.Store, string, *upstreamStub) {
	t.Helper()
	srv, st, _ := newTestServer(t)
	(&fakeDeepSeekAccount{}).install(srv)

	deepseek := &upstreamStub{}
	dsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deepseek.record(r)
		if r.Header.Get("Authorization") != "Bearer "+deepseekKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"Authentication Fails"}}`)
			return
		}
		switch r.URL.Path {
		case "/models":
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"deepseek-flash","name":"DeepSeek-V4.1-Flash","context_window":1048576}]}`)
		case "/anthropic/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, deepseekStream)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(dsSrv.Close)
	srv.relays["deepseek"].BaseURL = dsSrv.URL
	base, cancel, done := startServer(t, srv)
	t.Cleanup(func() { cancel(); <-done })
	return srv, st, base, deepseek
}

type accountAnswer struct {
	Account struct {
		ID       string `json:"id"`
		Provider string `json:"provider"`
		Email    string `json:"email"`
		Quota    *struct {
			Allowed bool `json:"allowed"`
			Limits  []struct {
				Title  string `json:"title"`
				Amount string `json:"amount"`
			} `json:"limits"`
		} `json:"quota"`
	} `json:"account"`
	Renewed bool `json:"renewed"`
}

// A key is added through the admin API: tried first, stored as an account
// named by its last characters, its balance read before answering. A
// refused key stores nothing; the same key again renews the one account,
// and a reconnect gives the chosen account a new key.
func TestDeepSeekAccountConnectsByKey(t *testing.T) {
	srv, st, _, _ := deepseekUpstream(t)
	base, c := adminAPI(t, srv)

	status, body := call(t, base, http.MethodPost, "/admin/accounts/key", `{"provider":"deepseek","key":"sk-wrong"}`, c)
	if status != http.StatusBadGateway || !strings.Contains(string(body), "key_refused") {
		t.Fatalf("a refused key: %d %s", status, body)
	}
	if accts, _ := st.ListAccounts(t.Context()); len(accts) != 0 {
		t.Fatalf("a refused key stored %d accounts", len(accts))
	}

	status, body = call(t, base, http.MethodPost, "/admin/accounts/key", `{"provider":"deepseek","key":"`+deepseekKey+`"}`, c)
	if status != http.StatusOK {
		t.Fatalf("add: %d %s", status, body)
	}
	added := decode[accountAnswer](t, body)
	if added.Account.Provider != "deepseek" || added.Account.Email != "DeepSeek key …0001" || added.Renewed {
		t.Fatalf("added = %+v", added)
	}
	if q := added.Account.Quota; q == nil || !q.Allowed || len(q.Limits) != 1 || q.Limits[0].Amount != "7.50 USD" {
		t.Errorf("its balance = %+v", q)
	}
	if strings.Contains(string(body), deepseekKey) {
		t.Error("the answer carries the key")
	}

	status, body = call(t, base, http.MethodPost, "/admin/accounts/key", `{"provider":"deepseek","key":"`+deepseekKey+`"}`, c)
	if again := decode[accountAnswer](t, body); status != http.StatusOK || !again.Renewed || again.Account.ID != added.Account.ID {
		t.Errorf("the same key again: %d %+v", status, again)
	}

	status, body = call(t, base, http.MethodPost, "/admin/accounts/key",
		`{"provider":"deepseek","key":"sk-deepseek-rotated-9999","account_id":"`+added.Account.ID+`"}`, c)
	rotated := decode[accountAnswer](t, body)
	if status != http.StatusOK || !rotated.Renewed || rotated.Account.ID != added.Account.ID || rotated.Account.Email != added.Account.Email {
		t.Errorf("a new key for the account: %d %+v", status, rotated)
	}
	if accts, _ := st.ListAccounts(t.Context()); len(accts) != 1 {
		t.Errorf("%d accounts, want the one", len(accts))
	}
}

// Claude Code's request reaches DeepSeek as it was sent — at DeepSeek's
// Messages address, with the key as the bearer and the slot's model, the
// client's own credential gone — and its answer comes back as streamed,
// recorded with the cache hit. Codex's reaches it translated into Messages.
func TestClientsReachADeepSeekSlot(t *testing.T) {
	srv, st, base, deepseek := deepseekUpstream(t)
	abase, c := adminAPI(t, srv)
	if status, body := call(t, abase, http.MethodPost, "/admin/accounts/key", `{"provider":"deepseek","key":"`+deepseekKey+`"}`, c); status != http.StatusOK {
		t.Fatalf("add: %d %s", status, body)
	}
	_, key := newClient(t, st, "laptop", "claude-code", map[string]store.Binding{"main": {Model: "deepseek-flash"}})

	sent := `{"model":"large","max_tokens":10,"stream":true,"system":[{"type":"text","text":"be terse","cache_control":{"type":"ephemeral"}}],` +
		`"messages":[{"role":"user","content":"hi"}]}`
	resp, body := send(t, base+"/v1/messages", key, "claude-cli/2.1.274 (external, sdk-cli)", sent,
		map[string]string{"X-Claude-Code-Session-Id": "sess-ds", "Anthropic-Version": "2023-06-01"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
	for _, want := range []string{"event: message_start", `"text":"hi"`, "event: message_stop"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the stream lacks %s:\n%s", want, body)
		}
	}
	turns := deepseek.turns()
	if len(turns) != 1 {
		t.Fatalf("DeepSeek was sent %d turns", len(turns))
	}
	got := turns[0]
	if got.path != "/anthropic/v1/messages" || got.header.Get("Authorization") != "Bearer "+deepseekKey ||
		got.header.Get("X-Api-Key") != "" || strings.Contains(string(got.body), key) {
		t.Errorf("sent %s with %v", got.path, got.header)
	}
	// The one change the gateway makes: the slot's name becomes the model.
	want := strings.Replace(sent, `"model":"large"`, `"model":"deepseek-flash"`, 1)
	if string(got.body) != want {
		t.Errorf("the body changed on its way:\n got %s\nwant %s", got.body, want)
	}
	if e := nthEvent(t, st, 1); e.Provider != "deepseek" || e.Model != "deepseek-flash" || e.VirtualModel != "large" ||
		e.InputTokens != 30 || e.CacheReadTokens != 200 || e.OutputTokens != 3 || e.Status != http.StatusOK {
		t.Errorf("the turn was recorded as %+v", e)
	}

	// Codex: Responses, translated into Messages for DeepSeek as for Claude.
	_, ckey := newClient(t, st, "codex", "codex", map[string]store.Binding{"main": {Model: "deepseek-flash"}})
	resp, body = send(t, base+"/v1/responses", ckey, "codex_cli_rs/0.200.0",
		`{"model":"large","instructions":"be terse","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"stream":true}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "response.completed") {
		t.Fatalf("codex: %d %s", resp.StatusCode, body)
	}
	turns = deepseek.turns()
	if len(turns) != 2 || turns[1].path != "/anthropic/v1/messages" {
		t.Fatalf("turns = %d", len(turns))
	}
	var msg struct {
		Model    string          `json:"model"`
		Messages json.RawMessage `json:"messages"`
	}
	if json.Unmarshal(turns[1].body, &msg) != nil || msg.Model != "deepseek-flash" || !strings.Contains(string(msg.Messages), "hi") {
		t.Errorf("codex's turn was sent as %s", turns[1].body)
	}
}
