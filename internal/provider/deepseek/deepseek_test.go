package deepseek

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"claudication/internal/oauth"
	"claudication/internal/provider"
	"claudication/internal/testenv"
)

// The suite needs no network; see testenv. The bodies are shaped as
// DeepSeek's documentation gives them (doc.go), not measured.
func TestMain(m *testing.M) { testenv.Offline(m) }

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func clientFor(h http.HandlerFunc) *http.Client {
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec.Result(), nil
	})}
}

const balanceBody = `{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"12.34","granted_balance":"0.00","topped_up_balance":"12.34"}]}`

// A key is tried on the balance, with itself as the bearer, and becomes an
// account known by a fingerprint: the same key twice is the same account,
// and the stored name shows only its last characters.
func TestConnectTriesTheKeyAndNamesItByAFingerprint(t *testing.T) {
	var auth, url string
	c := clientFor(func(w http.ResponseWriter, r *http.Request) {
		auth, url = r.Header.Get("Authorization"), r.URL.String()
		_, _ = io.WriteString(w, balanceBody)
	})
	res, err := Accounts{}.Connect(t.Context(), c, "  sk-0123456789abcdef  ")
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer sk-0123456789abcdef" || url != BaseURL+"/user/balance" {
		t.Errorf("asked %s with %q", url, auth)
	}
	if res.AccessToken != "sk-0123456789abcdef" || res.RefreshToken != "" || !res.ExpiresAt.Equal(neverExpires) {
		t.Errorf("result = %+v", res)
	}
	if !strings.HasPrefix(res.AccountUUID, "key-") || strings.Contains(res.AccountUUID, "sk-") {
		t.Errorf("identity %q", res.AccountUUID)
	}
	if res.Email != "DeepSeek key …cdef" {
		t.Errorf("name %q", res.Email)
	}
	again, _ := Accounts{}.Connect(t.Context(), c, "sk-0123456789abcdef")
	if again.AccountUUID != res.AccountUUID {
		t.Error("the same key is two accounts")
	}
}

func TestARefusedKeyIsNotConnected(t *testing.T) {
	c := clientFor(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"Authentication Fails","type":"authentication_error"}}`)
	})
	_, err := Accounts{}.Connect(t.Context(), c, "sk-wrong")
	if !errors.Is(err, ErrKeyRefused) || err.Error() != "DeepSeek refused that key: Authentication Fails" {
		t.Errorf("err = %v", err)
	}
	if _, err := (Accounts{}).Connect(t.Context(), c, " "); !errors.Is(err, ErrKeyRefused) {
		t.Errorf("an empty key: %v", err)
	}
}

// A key is never refreshed: asked to, it says the grant is gone, which is
// what makes the account ask for a new key after a 401.
func TestAKeyIsNotRefreshed(t *testing.T) {
	_, err := Accounts{}.Refresh(t.Context(), http.DefaultClient, "")
	if !errors.Is(err, oauth.ErrInvalidGrant) {
		t.Errorf("err = %v", err)
	}
}

// The balance is the account's usage: no windows, a row per currency drawn
// as an amount, and critical once DeepSeek will not serve.
func TestTheBalanceIsTheUsage(t *testing.T) {
	c := clientFor(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, balanceBody) })
	q, err := Accounts{}.Usage(t.Context(), c, provider.Credential{Token: "sk"})
	if err != nil {
		t.Fatal(err)
	}
	if q.Limited || len(q.Windows) != 0 {
		t.Errorf("quota = %+v", q)
	}
	rows := Accounts{}.Limits(q.Detail)
	if len(rows) != 1 || rows[0].Amount != "12.34 USD" || rows[0].Severity != "normal" {
		t.Errorf("rows = %+v", rows)
	}

	empty := `{"is_available":false,"balance_infos":[{"currency":"CNY","total_balance":"0.00"}]}`
	c = clientFor(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, empty) })
	q, _ = Accounts{}.Usage(t.Context(), c, provider.Credential{Token: "sk"})
	rows = Accounts{}.Limits(q.Detail)
	if !q.Limited || len(rows) != 1 || rows[0].Severity != "critical" || rows[0].Amount != "0.00 CNY" {
		t.Errorf("an empty balance: %+v %+v", q, rows)
	}
}

// The list is DeepSeek's OpenAI-shaped one, read into the gateway's.
func TestModelList(t *testing.T) {
	method, path, body := Provider{}.ModelsRequest("limit=5", provider.Credential{})
	if method != http.MethodGet || path != "/models" || body != nil {
		t.Errorf("models request = %s %s", method, path)
	}
	out, err := Provider{}.ModelList([]byte(`{"object":"list","data":[
		{"id":"deepseek-flash","object":"model","owned_by":"deepseek","name":"DeepSeek-V4.1-Flash","context_window":1048576,"max_output_tokens":393216},
		{"id":"deepseek-v4-pro","object":"model","owned_by":"deepseek"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Data) != 2 || got.Data[0]["id"] != "deepseek-flash" || got.Data[0]["display_name"] != "DeepSeek-V4.1-Flash" ||
		got.Data[0]["max_input_tokens"] != float64(1048576) || got.Data[0]["provider"] != ID || got.Data[1]["type"] != "model" {
		t.Errorf("list = %s", out)
	}
}

// The key replaces whatever credential the request carried as a bearer;
// the client's other headers stay.
func TestAuthorize(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, BaseURL+MessagesPath, nil)
	r.Header.Set("anthropic-beta", "files-api-2025-04-14")
	Provider{}.Authorize(r, provider.Credential{Token: "sk-key"})
	if r.Header.Get("Authorization") != "Bearer sk-key" || r.Header.Get("anthropic-beta") != "files-api-2025-04-14" {
		t.Errorf("headers = %v", r.Header)
	}
}

func TestProbe(t *testing.T) {
	var sent map[string]any
	c := clientFor(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != MessagesPath {
			t.Errorf("probe went to %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"deepseek-flash",
			"content":[{"type":"text","text":"pong"}],"stop_reason":"end_turn","usage":{"input_tokens":12,"output_tokens":1}}`)
	})
	res := Accounts{}.Probe(t.Context(), c, provider.Credential{Token: "sk"}, "")
	if !res.OK || res.Reply != "pong" || res.Model != "deepseek-flash" || res.InputTokens != 12 {
		t.Errorf("probe = %+v", res)
	}
	if sent["model"] != probeModel || sent["thinking"].(map[string]any)["type"] != "disabled" {
		t.Errorf("sent %v", sent)
	}
}

func TestErrorCode(t *testing.T) {
	a := Accounts{}
	if got := a.ErrorCode(402, `{"type":"error","error":{"type":"billing_error","message":"Insufficient Balance"}}`); got != "billing_error" {
		t.Errorf("402 = %q", got)
	}
	if got := a.ErrorCode(200, ""); got != "" {
		t.Errorf("success = %q", got)
	}
	if got := a.ErrorCode(0, "connection reset"); got != "no_answer" {
		t.Errorf("no answer = %q", got)
	}
}
