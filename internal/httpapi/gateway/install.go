package gateway

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"claudication/internal/httpapi/httpx"
	"claudication/internal/service/install"
)

// handleInstall serves the script a client's install command runs:
//
//	/i/<code>[?shell=sh|ps1]
//
// The code is the only credential: random, minutes old and good for one
// fetch, and short, to be typed (internal/service/install says why forty
// bits is enough). Each request spends the unauthenticated budget, which is
// what makes guessing at codes slow.
//
// Which script is the shell's own: PowerShell's Invoke-RestMethod says
// "PowerShell/" in its User-Agent — Windows PowerShell 5.1 as
// WindowsPowerShell/5.1, PowerShell 7 as PowerShell/7.x, as Microsoft
// documents them; not measured here — and curl and wget say their names, so
// one command line serves either shell. ?shell= still says it outright. The fetch that
// takes a link marks its client set up, which is when the client's page
// stops offering the key and the command.
//
// What goes wrong is said in the body, as a script that fails with the reason
// — never a page, since what comes back is being piped into a shell — and, on
// the sh path, in the status too: 401 for a token missing, unknown or expired,
// 410 for one already used, 400 for a shell the address cannot mean, which is
// what `curl -f` refuses on. The PowerShell path answers 200 whatever the
// reason: `irm … | iex` throws on a non-2xx before iex runs, so a status there
// would swallow the body's message instead of showing it (the install command
// is the no-`-f` `curl -sL | sh` / `irm | iex`, which shows the body either
// way).
func (s *Gateway) handleInstall(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	shell := q.Get("shell")
	if shell == "" && strings.Contains(r.Header.Get("User-Agent"), "PowerShell/") {
		shell = "ps1"
	}
	ps := shell == "ps1"
	fail := func(status int, msg string) {
		if ps {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(install.Failure(ps, msg)))
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// It carries a key: no cache anywhere may keep it.
	w.Header().Set("Cache-Control", "no-store")

	ip := httpx.ClientIP(r.Context())
	if !s.anonLimiter.AllowPerMinute(ip, s.cfg.Limits.AnonPerMinute) {
		fail(http.StatusTooManyRequests, "too many requests; try again in a minute.")
		return
	}
	if shell != "" && shell != "sh" && shell != "ps1" {
		fail(http.StatusBadRequest, "shell must be sh or ps1.")
		return
	}
	if shell == "" {
		shell = "sh"
	}
	bundle, err := s.install.Take(r.PathValue("code"), ip, shell)
	switch {
	case errors.Is(err, install.ErrUsed):
		fail(http.StatusGone, err.Error()+".")
		return
	case err != nil:
		fail(http.StatusUnauthorized, err.Error()+".")
		return
	}
	// An update's client is configured already, and its fetch is recorded as
	// the update link's own use (install.Bundle, Update).
	if !bundle.Update {
		if err := s.store.MarkConfigured(r.Context(), bundle.ClientID); err != nil {
			s.log.Warn("could not mark a client configured", "client", bundle.ClientID, "err", err)
		}
	}
	// The address the files point at is now the one this machine has: what
	// an update the client's agent asks for writes again (internal/httpapi/
	// agent), rather than an address read off its request.
	if bundle.Base != "" {
		if err := s.store.SetClientBase(r.Context(), bundle.ClientID, bundle.Base); err != nil {
			s.log.Warn("could not record a client's address", "client", bundle.ClientID, "err", err)
		}
	}
	script := install.Shell(bundle)
	if ps {
		script = install.PowerShell(bundle)
	}
	_, _ = w.Write([]byte(script))
}

// handlePrompt serves /i with no code: a script that asks for one and
// fetches /i/<code> (install.Prompt), so the one line to remember is
// curl -sL https://gateway/i | sh. It fetches from the public URL when one
// is set, else from the address the command was typed with — the Host it
// came to, over HTTPS when the connection or the proxy in front says so.
// X-Forwarded-Proto is taken from anyone here: whoever forges it changes
// only the script they are sent, and -L follows a proxy's redirect from
// plain HTTP either way. It carries nothing secret, and spends the
// unauthenticated budget as any request without a key does.
func (s *Gateway) handlePrompt(w http.ResponseWriter, r *http.Request) {
	ps := r.URL.Query().Get("shell") == "ps1" ||
		(r.URL.Query().Get("shell") == "" && strings.Contains(r.Header.Get("User-Agent"), "PowerShell/"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// As handleInstall: the body carries the reason, and the status too on sh;
	// the PowerShell path answers 200 so irm does not throw the body away.
	fail := func(status int, msg string) {
		if ps {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(install.Failure(ps, msg)))
	}
	if !s.anonLimiter.AllowPerMinute(httpx.ClientIP(r.Context()), s.cfg.Limits.AnonPerMinute) {
		fail(http.StatusTooManyRequests, "too many requests; try again in a minute.")
		return
	}
	base := strings.TrimRight(s.cfg.PublicURL, "/")
	if base == "" {
		if !plainHost.MatchString(r.Host) {
			fail(http.StatusBadRequest, "this address cannot be fetched from; use the command on the client page.")
			return
		}
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]), "https") {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	_, _ = w.Write([]byte(install.Prompt(base, ps)))
}

// plainHost is a Host header that is only a name or an address and a port.
var plainHost = regexp.MustCompile(`^[A-Za-z0-9.\-]+(:[0-9]+)?$|^\[[0-9A-Fa-f:.]+\](:[0-9]+)?$`)
