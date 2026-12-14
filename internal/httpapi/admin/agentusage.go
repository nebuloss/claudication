package admin

import (
	"context"
	"fmt"
	"math"
	"time"

	"claudication/internal/service/clients"
	"claudication/internal/store"
)

// What a client's own agent may know of the subscriptions it draws on, for
// the MCP server's usage tool (internal/httpapi/agent): how full each
// provider's pool is, when each window resets, and how much of it this
// client spent — in the window, and since a moment the agent names, so that
// "tell me when this task has cost 5%" is one number to compare.
//
// Per provider and never per account: the agent is told nothing about the
// accounts (go doc ./internal/httpapi/agent), and a pool is what it draws
// on — the gateway moves to the next account when one is full.
//
// The pool's figure is the mean of its switched-on accounts' utilisation,
// over those that report the window, as the shares divide (keyshare.go): two
// accounts, one full and one empty, is a pool half used. The client's own
// figures are keyshare.go's estimate, and carry its two caveats: anything
// else on the same accounts is counted as the gateway's clients, and the
// weights are the price list's ratios, not the provider's own arithmetic.

// AgentUsage is the usage tool's answer.
type AgentUsage struct {
	CheckedAt time.Time `json:"checked_at"`
	// Since is the moment SpentSince figures count from, when one was asked.
	Since     *time.Time      `json:"since,omitempty"`
	Providers []ProviderUsage `json:"providers"`
	// Alerts are the thresholds asked about that are crossed, one sentence
	// each; empty when none is, or none was asked about.
	Alerts []string `json:"alerts"`
}

// ProviderUsage is one provider's pool.
type ProviderUsage struct {
	Provider string `json:"provider"`
	Title    string `json:"title"`
	// Accounts is how many switched-on accounts report a window.
	Accounts int `json:"accounts"`
	// ReadAt is the oldest of the figures: each account's are polled.
	ReadAt   time.Time    `json:"read_at"`
	FiveHour *WindowUsage `json:"five_hour,omitempty"`
	SevenDay *WindowUsage `json:"seven_day,omitempty"`
}

// WindowUsage is one window of one pool, in percent of the pool.
type WindowUsage struct {
	// Used is how full the pool is, by everything that uses its accounts.
	Used float64 `json:"used_percent"`
	// AtLimit is how many of the pool's accounts are full.
	AtLimit int `json:"accounts_full"`
	// ResetsAt is the soonest reset: when room first comes back.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	// Spent is this client's estimated part of Used.
	Spent float64 `json:"spent_percent"`
	// SpentSince is the part of Spent since AgentUsage.Since; a moment
	// before the window's current period counts from the period's start.
	SpentSince *float64 `json:"spent_since_percent,omitempty"`
}

// UsageOf is one client's view of the subscription pools, for the agent's
// usage tool, to which the composition root hands it. since is zero when the
// agent named no moment; usedAt and spentAt are the thresholds it asked
// about (alerts). ok is false when there is no usage history to estimate
// from.
func (s *Admin) UsageOf(ctx context.Context, keyID string, since time.Time, usedAt, spentAt []float64) (AgentUsage, bool) {
	if !s.cfg.Usage.Enabled() {
		return AgentUsage{}, false
	}
	windows, err := s.subscriptionWindows(ctx)
	if err != nil {
		s.log.Warn("agent usage unavailable", "err", err)
		return AgentUsage{}, false
	}
	// What the client sent each account since the moment, read only when a
	// moment was named and only from where it falls inside a period.
	var since5, since7 map[string]float64
	if !since.IsZero() {
		since5, since7 = map[string]float64{}, map[string]float64{}
		for _, w := range windows {
			if w.disabled {
				continue
			}
			for _, x := range []struct {
				start time.Time
				into  map[string]float64
			}{{w.start5, since5}, {w.start7, since7}} {
				weights, err := s.store.KeyWeights(ctx, w.id, later(since, x.start))
				if err != nil {
					s.log.Warn("agent usage unavailable", "err", err)
					return AgentUsage{}, false
				}
				x.into[w.id] = weights[keyID]
			}
		}
	}
	u := usageOf(keyID, windows, since, since5, since7, time.Now())
	u.Alerts = u.alerts(usedAt, spentAt)
	return u, true
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// usageOf is the arithmetic, apart from the store, checked against numbers
// worked by hand. since5 and since7 are the client's weighted tokens on each
// account since the moment, nil when none was named.
func usageOf(keyID string, accounts []accountWindows, since time.Time, since5, since7 map[string]float64, now time.Time) AgentUsage {
	out := AgentUsage{CheckedAt: now, Providers: []ProviderUsage{}, Alerts: []string{}}
	if !since.IsZero() {
		out.Since = &since
	}
	type pool struct {
		p          *ProviderUsage
		with5, all int
	}
	var order []*pool
	pools := map[string]*pool{}
	for _, a := range accounts {
		if a.disabled {
			continue
		}
		pl := pools[a.provider]
		if pl == nil {
			pl = &pool{p: &ProviderUsage{Provider: a.provider, Title: clients.ProviderTitle(a.provider), ReadAt: a.readAt}}
			pools[a.provider] = pl
			order = append(order, pl)
		}
		p := pl.p
		p.Accounts++
		pl.all++
		if a.readAt.Before(p.ReadAt) {
			p.ReadAt = a.readAt
		}
		if a.has5 {
			pl.with5++
			p.FiveHour = add(p.FiveHour, a.util5, a.reset5, a.weight5, keyID, since5, a.id, now)
		}
		p.SevenDay = add(p.SevenDay, a.util7, a.reset7, a.weight7, keyID, since7, a.id, now)
	}
	for _, pl := range order {
		mean(pl.p.FiveHour, pl.with5)
		mean(pl.p.SevenDay, pl.all)
		out.Providers = append(out.Providers, *pl.p)
	}
	return out
}

// add folds one account's window into the pool's running sums: Used, Spent
// and SpentSince hold totals of percentage points until mean divides them.
func add(w *WindowUsage, util float64, reset time.Time, weights map[string]float64, keyID string,
	since map[string]float64, accountID string, now time.Time) *WindowUsage {
	if w == nil {
		w = &WindowUsage{}
		if since != nil {
			w.SpentSince = new(float64)
		}
	}
	w.Used += util
	if util >= store.AtLimit {
		w.AtLimit++
	}
	if !reset.IsZero() && reset.After(now) && (w.ResetsAt == nil || reset.Before(*w.ResetsAt)) {
		r := reset
		w.ResetsAt = &r
	}
	var total float64
	for _, v := range weights {
		total += v
	}
	if total > 0 {
		w.Spent += weights[keyID] / total * util
		if since != nil {
			*w.SpentSince += math.Min(since[accountID], weights[keyID]) / total * util
		}
	}
	return w
}

// mean turns a window's sums over n accounts into percent of the pool,
// rounded to a tenth: the figures are an estimate off a poll.
func mean(w *WindowUsage, n int) {
	if w == nil || n == 0 {
		return
	}
	d := float64(n)
	w.Used = tenth(w.Used / d)
	w.Spent = tenth(w.Spent / d)
	if w.SpentSince != nil {
		*w.SpentSince = tenth(*w.SpentSince / d)
	}
}

func tenth(v float64) float64 { return math.Round(v*10) / 10 }

// alerts are the thresholds an agent asked about that are crossed: usedAt
// against how full each pool is, spentAt against what the client spent —
// since the moment when one was named, else in the window. One sentence
// each, for the agent to say as it is.
func (u AgentUsage) alerts(usedAt, spentAt []float64) []string {
	out := []string{}
	for _, p := range u.Providers {
		for _, x := range []struct {
			name string
			w    *WindowUsage
		}{{"5-hour", p.FiveHour}, {"7-day", p.SevenDay}} {
			if x.w == nil {
				continue
			}
			if t, ok := highestCrossed(x.w.Used, usedAt); ok {
				out = append(out, fmt.Sprintf("%s's %s window is %.1f%% used, past %g%%%s.",
					p.Title, x.name, x.w.Used, t, resets(x.w.ResetsAt, u.CheckedAt)))
			}
			spent, what := x.w.Spent, "in the current period"
			if x.w.SpentSince != nil {
				spent, what = *x.w.SpentSince, "since "+u.Since.UTC().Format(time.RFC3339)
			}
			if t, ok := highestCrossed(spent, spentAt); ok {
				out = append(out, fmt.Sprintf("This client spent an estimated %.1f%% of %s's %s window %s, past %g%%.",
					spent, p.Title, x.name, what, t))
			}
		}
	}
	return out
}

// highestCrossed is the highest threshold v has reached, so 82% against 50
// and 80 says 80 once rather than both.
func highestCrossed(v float64, thresholds []float64) (float64, bool) {
	best, ok := 0.0, false
	for _, t := range thresholds {
		if v >= t && (!ok || t > best) {
			best, ok = t, true
		}
	}
	return best, ok
}

func resets(at *time.Time, now time.Time) string {
	if at == nil {
		return ""
	}
	return "; it resets in " + at.Sub(now).Round(time.Minute).String()
}
