package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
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
