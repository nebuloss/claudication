package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"claudication/internal/store"
)

// The installer end to end over HTTP: the admin API writes a client's files,
// key and all, for the address the page gives, the install address serves
// them as a script once, the client's page sees
// the link waiting and then used, and from then on neither the key nor a new
// link is offered — until the key is regenerated. Every way of asking wrongly
// is a status a pipe can refuse on, with a script that says why.
func TestInstallAddress(t *testing.T) {
	srv, st, _ := newTestServer(t)
	c, _ := newClient(t, st, "laptop", "crush", nil)
	base, ck := adminAPI(t, srv)

	files := `{"base":"https://gw.example"}`
	link := func() string {
		t.Helper()
		status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/install", files, ck)
		if status != http.StatusOK {
			t.Fatalf("make a link: %d %s", status, body)
		}
		var made struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(body, &made)
		return made.Token
	}
	type state struct {
		Client struct {
			ConfiguredAt string `json:"configured_at"`
			Install      struct {
				State    string            `json:"state"`
				Commands map[string]string `json:"commands"`
				Used     *struct {
					IP    string `json:"ip"`
					Shell string `json:"shell"`
				} `json:"used"`
			} `json:"install"`
		} `json:"client"`
	}
	page := func() state {
		t.Helper()
		_, body := call(t, base, http.MethodGet, "/admin/clients/"+c.ID, "", ck)
		return decode[state](t, body)
	}
	get := func(query string) (int, string) {
		t.Helper()
		resp, err := http.Get(installURL(base, query))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if s := page().Client.Install.State; s != "none" {
		t.Errorf("before a link: %q", s)
	}
	token := link()
	if p := page(); p.Client.Install.State != "waiting" || p.Client.ConfiguredAt != "" ||
		// The lines are the gateway's to write, for the page to show.
		p.Client.Install.Commands["sh"] != "curl -sL https://gw.example/i/"+token+" | sh" ||
		p.Client.Install.Commands["ps1"] != "irm https://gw.example/i/"+token+" | iex" {
		t.Errorf("made: %+v", p)
	}
	for _, q := range []struct {
		query  string
		status int
	}{
		{"token=nope&shell=sh", http.StatusUnauthorized},
		{"token=ZZZZ-ZZZZ&shell=sh", http.StatusUnauthorized},
		{"token=" + token + "&shell=bash", http.StatusBadRequest},
	} {
		status, script := get(q.query)
		if status != q.status || !strings.Contains(script, "exit 1") {
			t.Errorf("%s: %d, want %d\n%s", q.query, status, q.status, script)
		}
	}
	if status, script := get("token=" + token + "&shell=ps1"); status != http.StatusOK ||
		!strings.Contains(script, `AppData\Local\crush\crush.json`) || !strings.Contains(script, `.config\crush\crush.json`) {
		t.Fatalf("ps1: %d\n%s", status, script)
	}
	// Single use: the second fetch is told so, and the page sees it used.
	if status, script := get("token=" + token + "&shell=sh"); status != http.StatusGone ||
		!strings.Contains(script, "already used") {
		t.Errorf("a second fetch: %d\n%s", status, script)
	}
	p := page()
	if p.Client.Install.State != "used" || p.Client.Install.Used == nil || p.Client.Install.Used.Shell != "ps1" ||
		p.Client.ConfiguredAt == "" {
		t.Errorf("after the fetch: %+v", p)
	}
	// The fetch records the address the machine was set up with, which an
	// update its agent asks for writes again.
	if got, _ := st.Client(t.Context(), c.ID); got.Base != "https://gw.example" {
		t.Errorf("the recorded address: %q", got.Base)
	}
	// Configured: neither the key nor another link is offered.
	if status, body := call(t, base, http.MethodGet, "/admin/keys/"+c.ID+"/secret", "", ck); status != http.StatusConflict ||
		!strings.Contains(string(body), "configured") {
		t.Errorf("secret of a configured client: %d %s", status, body)
	}
	if status, _ := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/install", files, ck); status != http.StatusConflict {
		t.Errorf("a link for a configured client: %d", status)
	}
	// A new key is a client to set up again.
	if status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/rotate", "", ck); status != http.StatusOK {
		t.Fatalf("rotate: %d %s", status, body)
	}
	if p := page(); p.Client.ConfiguredAt != "" || p.Client.Install.State != "none" {
		t.Errorf("after a new key: %+v", p)
	}
	if status, _ := call(t, base, http.MethodGet, "/admin/keys/"+c.ID+"/secret", "", ck); status != http.StatusOK {
		t.Errorf("the new key is not offered: %d", status)
	}
	_, secret := call(t, base, http.MethodGet, "/admin/keys/"+c.ID+"/secret", "", ck)
	plain := decode[struct{ Plaintext string }](t, secret).Plaintext
	if status, script := get("token=" + link() + "&shell=sh"); status != http.StatusOK || !strings.Contains(script, ".config/crush/crush.json") ||
		!strings.Contains(script, `"api_key": "`+plain+`"`) || !strings.Contains(script, `"url": "https://gw.example/mcp"`) {
		t.Errorf("sh after a new key, its key and the MCP server in it: %d\n%s", status, script)
	}

	// An address that is no address, or would be read as more than text in a
	// shell or a file, is refused at once.
	if status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/rotate", "", ck); status != http.StatusOK {
		t.Fatalf("rotate: %d %s", status, body)
	}
	for _, bad := range []string{`{"base":"gw.example"}`, `{"base":"https://gw.example/'$(id)"}`, `{}`} {
		if status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/install", bad, ck); status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, status, body)
		}
	}
	// A custom client has no files.
	custom, _ := newClient(t, st, "sdk", "custom", nil)
	if status, _ := call(t, base, http.MethodPost, "/admin/keys/"+custom.ID+"/install", files, ck); status != http.StatusBadRequest {
		t.Errorf("a custom client's install: %d", status)
	}
	if status, _ := call(t, base, http.MethodPost, "/admin/keys/nope/install", files, ck); status != http.StatusNotFound {
		t.Errorf("an unknown key: %d", status)
	}
}

// The update command end to end: offered only for a client already set up,
// written by the gateway without the key, served once as a script that holds
// neither the secret nor its prefix, and recorded as the update's
// own use, leaving the install's record and the configured date as they
// were. A new key forgets it, since what it keeps on disk would be the old.
func TestUpdateAddress(t *testing.T) {
	srv, st, _ := newTestServer(t)
	c, plain := newClient(t, st, "laptop", "claude-code", nil)
	base, ck := adminAPI(t, srv)
	key, err := st.Key(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	prefix := store.KeyPrefix + key.Prefix

	keyless := `{"base":"https://gw.example"}`
	type state struct {
		Client struct {
			ConfiguredAt string `json:"configured_at"`
			Install      struct {
				State string `json:"state"`
				Used  *struct {
					Shell string `json:"shell"`
				} `json:"used"`
			} `json:"install"`
			Update struct {
				State string `json:"state"`
				Token string `json:"token"`
				Used  *struct {
					Shell string `json:"shell"`
				} `json:"used"`
			} `json:"update"`
		} `json:"client"`
	}
	page := func() state {
		t.Helper()
		_, body := call(t, base, http.MethodGet, "/admin/clients/"+c.ID, "", ck)
		return decode[state](t, body)
	}
	get := func(query string) (int, string) {
		t.Helper()
		resp, err := http.Get(installURL(base, query))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Not set up yet: its install command is the way, key and all.
	if status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/update", keyless, ck); status != http.StatusConflict {
		t.Errorf("an update for a client not set up: %d %s", status, body)
	}
	// Set it up with its install command.
	status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/install", keyless, ck)
	if status != http.StatusOK {
		t.Fatalf("install link: %d %s", status, body)
	}
	if status, _ := get("token=" + decode[struct{ Token string }](t, body).Token + "&shell=sh"); status != http.StatusOK {
		t.Fatalf("install fetch: %d", status)
	}
	configured := page().Client.ConfiguredAt
	if configured == "" {
		t.Fatal("not configured by its install")
	}

	if s := page().Client.Update.State; s != "none" {
		t.Errorf("an update link before one was asked for: %q", s)
	}

	status, body = call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/update", keyless, ck)
	if status != http.StatusOK {
		t.Fatalf("update link: %d %s", status, body)
	}
	token := decode[struct{ Token string }](t, body).Token
	if p := page(); p.Client.Update.State != "waiting" || p.Client.Update.Token != token || p.Client.Install.State != "used" {
		t.Errorf("made: %+v", p)
	}
	for _, shell := range []string{"ps1", "sh"} {
		status, script := get("token=" + token + "&shell=" + shell)
		if shell == "sh" {
			if status != http.StatusGone {
				t.Errorf("a second fetch of the update: %d", status)
			}
			continue
		}
		if status != http.StatusOK || !strings.Contains(script, "ANTHROPIC_MODEL") {
			t.Fatalf("update fetch: %d\n%s", status, script)
		}
		if strings.Contains(script, plain) || strings.Contains(script, prefix) {
			t.Errorf("the update script carries the key:\n%s", script)
		}
	}
	p := page()
	if p.Client.Update.State != "used" || p.Client.Update.Used == nil || p.Client.Update.Used.Shell != "ps1" {
		t.Errorf("after the update's fetch: %+v", p)
	}
	if p.Client.Install.Used == nil || p.Client.Install.Used.Shell != "sh" || p.Client.ConfiguredAt != configured {
		t.Errorf("the update rewrote the install's record: %+v", p)
	}
	// The key itself is still not offered.
	if status, _ := call(t, base, http.MethodGet, "/admin/keys/"+c.ID+"/secret", "", ck); status != http.StatusConflict {
		t.Errorf("secret after an update: %d", status)
	}

	// A new key forgets the update link with the install's.
	status, body = call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/update", keyless, ck)
	if status != http.StatusOK {
		t.Fatalf("second update link: %d %s", status, body)
	}
	token = decode[struct{ Token string }](t, body).Token
	if status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/rotate", "", ck); status != http.StatusOK {
		t.Fatalf("rotate: %d %s", status, body)
	}
	if status, _ := get("token=" + token + "&shell=sh"); status != http.StatusUnauthorized {
		t.Errorf("an update link outlived the key: %d", status)
	}
	if p := page(); p.Client.Update.State != "none" {
		t.Errorf("after a new key: %+v", p)
	}
}

// A client set up by hand is configured by its first request, refused or
// not, and its key stops being offered.
func TestFirstRequestConfiguresTheClient(t *testing.T) {
	srv, st, _ := newTestServer(t)
	c, plain := newClient(t, st, "box", "crush", nil)
	if err := st.SetClientDisabled(t.Context(), c.ID, true); err != nil {
		t.Fatal(err)
	}
	base, ck := adminAPI(t, srv)
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/messages", strings.NewReader(`{"model":"large"}`))
	req.Header.Set("X-Api-Key", plain)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a disabled client was served: %d", resp.StatusCode)
	}
	got, err := st.Client(t.Context(), c.ID)
	if err != nil || got.ConfiguredAt == nil {
		t.Errorf("not configured by its first request: %+v, %v", got.ConfiguredAt, err)
	}
	if status, _ := call(t, base, http.MethodGet, "/admin/keys/"+c.ID+"/secret", "", ck); status != http.StatusConflict {
		t.Errorf("secret after first use: %d", status)
	}
}

// installURL is the address a command fetches, from the token and shell of
// a query written as the tests write them: token=…&shell=….
func installURL(base, query string) string {
	q, _ := url.ParseQuery(query)
	u := base + "/i/" + q.Get("token")
	if sh := q.Get("shell"); sh != "" {
		u += "?shell=" + sh
	}
	return u
}

// A code is typed, so it is read as typed: any case, no dash, O for 0 and
// L for 1; and one address serves both shells, PowerShell known by its
// User-Agent. Each fetch is a fresh link, since each is single-use.
func TestInstallCodeAsTyped(t *testing.T) {
	srv, st, _ := newTestServer(t)
	base, ck := adminAPI(t, srv)
	c, _ := newClient(t, st, "typed", "crush", nil)
	fetch := func(path, ua string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header.Set("User-Agent", ua)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// The first is the install; once it is fetched the client is set up,
	// and the rest are update links, the same scripts without the key.
	kind := "install"
	link := func() string {
		t.Helper()
		status, body := call(t, base, http.MethodPost, "/admin/keys/"+c.ID+"/"+kind, `{"base":"https://gw.example"}`, ck)
		kind = "update"
		if status != http.StatusOK {
			t.Fatalf("link: %d %s", status, body)
		}
		return decode[struct{ Token string }](t, body).Token
	}
	typo := strings.NewReplacer("0", "o", "1", "l", "-", "")
	for _, tc := range []struct {
		ua, want string
	}{
		{"curl/8.5.0", "#!/bin/sh"},
		{"Mozilla/5.0 (Windows NT 10.0; Microsoft Windows 10.0.26100; en-US) PowerShell/7.4.6", "$ErrorActionPreference"},
		{"Mozilla/5.0 (Windows NT; Windows NT 10.0; en-US) WindowsPowerShell/5.1.26100.2161", "$ErrorActionPreference"},
	} {
		token := link()
		status, script := fetch("/i/"+strings.ToLower(typo.Replace(token)), tc.ua)
		if status != http.StatusOK || !strings.Contains(script, tc.want) {
			t.Errorf("%s: %d\n%.200s", tc.ua, status, script)
		}
	}
}

// /i with no code is a script that asks for one, fetching from the address
// the command was typed with: HTTPS when the proxy says so.
func TestInstallPrompt(t *testing.T) {
	srv, _, _ := newTestServer(t)
	base, _ := adminAPI(t, srv)
	get := func(host, proto, ua string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+"/i", nil)
		req.Host = host
		req.Header.Set("X-Forwarded-Proto", proto)
		req.Header.Set("User-Agent", ua)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if status, script := get("gw.lan:8317", "", "curl/8.5.0"); status != http.StatusOK ||
		!strings.Contains(script, `'http://gw.lan:8317/i/'"$code?shell=sh"`) {
		t.Errorf("sh: %d\n%s", status, script)
	}
	if status, script := get("gw.example", "https", "PowerShell/7.4.6"); status != http.StatusOK ||
		!strings.Contains(script, "'https://gw.example/i/' + $code") {
		t.Errorf("ps1 behind TLS: %d\n%s", status, script)
	}
}
