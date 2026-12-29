package gateway

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"claudication/internal/api"
	"claudication/internal/httpapi/httpx"
	"claudication/internal/service/limits"
	"claudication/internal/store"
)

// withinBudget answers whether the key may spend, and writes the refusal when
// it may not. Returns true to carry on. The counting is limits.Budgets'; this
// is the part that speaks HTTP.
//
// A key can overshoot its budget by one request, necessarily: what a request
// will cost is only known once it has been served. The budget is a ceiling on
// what has already been spent, not a reservation against what is about to be.
func (s *Gateway) withinBudget(w http.ResponseWriter, r *http.Request, p api.ErrorWriter, key store.APIKey) bool {
	if key.TokenBudget <= 0 || !s.cfg.Usage.Enabled() {
		// No budget, or no usage history to measure one against — enforcing a
		// budget with retention off would refuse everything the moment the
		// figure could not be read.
		return true
	}

	spent, err := s.budgets.SpentBy(r.Context(), key.ID)
	if err != nil {
		// Fail open, loudly. A database that cannot be read is a reason to
		// stop counting, not a reason to stop serving: turning a transient
		// storage fault into a total outage is the worse failure, and the
		// budget exists to bound spending rather than to guard anything.
		s.log.Error("could not read the token budget; allowing the request",
			"err", err, "api_key", key.Display(), "request_id", httpx.RequestID(r.Context()))
		return true
	}
	if spent < key.TokenBudget {
		return true
	}

	// Say when it frees up rather than leaving the client to guess. The window
	// rolls, so the first relief comes when the oldest counted request ages out.
	if at, ok := s.store.OldestSpendAt(r.Context(), key.ID, s.budgets.Now().Add(-limits.BudgetWindow)); ok {
		if wait := time.Until(at.Add(limits.BudgetWindow)); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		}
	}
	s.log.Warn("api key is over its token budget",
		"api_key", key.Display(), "api_key_name", key.Name,
		"spent", spent, "budget", key.TokenBudget,
		"request_id", httpx.RequestID(r.Context()))

	// rate_limit_error because that is the type a client knows how to read, and
	// this is the same shape of problem: too much, too soon, try later. In the
	// caller's own envelope: the Responses dialect turns it into slow_down,
	// the code Codex backs off on.
	p.WriteError(w, http.StatusTooManyRequests, api.KindRateLimit,
		fmt.Sprintf("this API key has spent %d of its %d token budget for the last %s",
			spent, key.TokenBudget, limits.BudgetWindow))
	return false
}

// withinSessionBudget answers whether one of a key's sessions may spend, and
// writes the refusal when it may not. A session budget is an orchestrator's
// ceiling on one of the agents it manages, set through the agent tools, beside
// the key's own budget — which withinBudget has already cleared when this
// runs. Returns true to carry on.
//
// The same shape as the key budget: a session may overshoot by one request,
// a storage fault fails open, and the refusal is a rate_limit the client knows
// how to back off on.
func (s *Gateway) withinSessionBudget(w http.ResponseWriter, r *http.Request, p api.ErrorWriter, key store.APIKey, conversation string) bool {
	if conversation == "" || !s.cfg.Usage.Enabled() {
		return true
	}
	budget := s.sessionBudgets.Budget(key.ID, conversation)
	if budget <= 0 {
		return true // no per-session ceiling on this one
	}
	spent, err := s.sessionBudgets.SpentBy(r.Context(), key.ID, conversation)
	if err != nil {
		s.log.Error("could not read a session token budget; allowing the request",
			"err", err, "api_key", key.Display(), "conversation", conversation,
			"request_id", httpx.RequestID(r.Context()))
		return true
	}
	if spent < budget {
		return true
	}

	if at, ok := s.store.OldestSessionSpendAt(r.Context(), key.ID, conversation,
		s.sessionBudgets.Now().Add(-limits.BudgetWindow)); ok {
		if wait := time.Until(at.Add(limits.BudgetWindow)); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		}
	}
	s.log.Warn("session is over its token budget",
		"api_key", key.Display(), "api_key_name", key.Name, "conversation", conversation,
		"spent", spent, "budget", budget, "request_id", httpx.RequestID(r.Context()))

	p.WriteError(w, http.StatusTooManyRequests, api.KindRateLimit,
		fmt.Sprintf("this session has spent %d of its %d token budget for the last %s, set for it through the gateway's agent tools",
			spent, budget, limits.BudgetWindow))
	return false
}

// runOf reads the run id and agent label a request carries. A minted run token
// (X-Claudication-Run) is believed only when the registry knows it, so a budget
// on a run cannot be forged by a client that does not hold its token; otherwise
// a W3C traceparent is read for grouping alone — its trace id is not a mint, so
// it is summed but never gated. The agent label is X-Claudication-Agent, or the
// traceparent's parent (span) id when the request names no agent. A request
// whose run id is neither a live mint nor a well-formed traceparent carries no
// run: it is billed to its key, not to any run.
func (s *Gateway) runOf(r *http.Request) (runID, agent string) {
	agent = api.CleanIdentifier(r.Header.Get(api.HeaderAgent))
	if tok := api.CleanIdentifier(r.Header.Get(api.HeaderRun)); tok != "" && s.runs.Known(tok) {
		return tok, agent
	}
	if trace, span, ok := parseTraceparent(r.Header.Get("traceparent")); ok {
		if agent == "" {
			agent = span
		}
		return trace, agent
	}
	// No run: an agent label without one would attach to nothing.
	return "", ""
}

// parseTraceparent reads a W3C Trace Context traceparent
// (version "-" trace-id "-" parent-id "-" trace-flags), returning its trace id
// as the run and its parent (span) id as the agent edge. ok is false for
// anything malformed — the field lengths and hex are checked, and the all-zero
// trace or parent id and version ff the spec forbids are rejected — so a junk
// header never becomes a run.
func parseTraceparent(v string) (traceID, parentID string, ok bool) {
	parts := strings.Split(v, "-")
	if len(parts) != 4 {
		return "", "", false
	}
	version, trace, parent, flags := parts[0], parts[1], parts[2], parts[3]
	if len(version) != 2 || len(trace) != 32 || len(parent) != 16 || len(flags) != 2 {
		return "", "", false
	}
	for _, p := range []string{version, trace, parent, flags} {
		if _, err := hex.DecodeString(p); err != nil {
			return "", "", false
		}
	}
	if version == "ff" || trace == strings.Repeat("0", 32) || parent == strings.Repeat("0", 16) {
		return "", "", false
	}
	return trace, parent, true
}

// withinRunBudget answers whether a run may spend, and writes the refusal when
// it may not. A run budget is an orchestrator's ceiling on a whole fleet of
// agents that may span machines and keys, summed across every key that carries
// the run id — the one ceiling neither withinBudget (one key) nor
// withinSessionBudget (one session) can enforce. Returns true to carry on. The
// same shape as the key budget: a run may overshoot by one request, a storage
// fault fails open, and the refusal is a rate_limit. A run with no budget — an
// ungated mint, or a traceparent trace, which is never a mint — is not gated.
func (s *Gateway) withinRunBudget(w http.ResponseWriter, r *http.Request, p api.ErrorWriter, runID string) bool {
	if runID == "" || !s.cfg.Usage.Enabled() {
		return true
	}
	budget := s.runs.Budget(runID)
	if budget <= 0 {
		return true
	}
	spent, err := s.runs.SpentBy(r.Context(), runID)
	if err != nil {
		s.log.Error("could not read a run token budget; allowing the request",
			"err", err, "run", runID, "request_id", httpx.RequestID(r.Context()))
		return true
	}
	if spent < budget {
		return true
	}

	if at, ok := s.store.OldestRunSpendAt(r.Context(), runID, s.runs.Now().Add(-limits.BudgetWindow)); ok {
		if wait := time.Until(at.Add(limits.BudgetWindow)); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		}
	}
	s.log.Warn("run is over its token budget",
		"run", runID, "spent", spent, "budget", budget, "request_id", httpx.RequestID(r.Context()))

	p.WriteError(w, http.StatusTooManyRequests, api.KindRateLimit,
		fmt.Sprintf("this run has spent %d of its %d token budget for the last %s, set for it through the gateway's agent tools",
			spent, budget, limits.BudgetWindow))
	return false
}

// spareFor takes a request the gateway makes for a client — naming its chat
// — against the client's limits, and says whether it may go: only when the
// client has room to spare, so the gateway's request is never why the
// client's own next one is refused. Under budget, and with a request of rate
// left beyond this one; that one is spent.
func (s *Gateway) spareFor(key store.APIKey) bool {
	if key.TokenBudget > 0 && s.cfg.Usage.Enabled() {
		spent, err := s.budgets.SpentBy(context.Background(), key.ID)
		if err != nil || spent >= key.TokenBudget {
			return false
		}
	}
	count, period := key.RPMLimit, key.Period()
	if count == 0 {
		count, period = s.cfg.Limits.RequestsPerMinute, time.Minute
	}
	return s.keyLimiter.AllowSpare(key.ID, count, period)
}
