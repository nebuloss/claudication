package limits

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"sync"
	"time"
)

// Runs is a registry of orchestrator runs: a run is the whole tree of agents
// an orchestrator summoned, which may span machines and keys, and a run budget
// is a ceiling on that tree's combined spend. Where SessionBudgets gate one
// key's session, a run groups and gates requests across different keys and
// boxes — the one thing neither the key budget nor the session budget can,
// since a summoned peer shares neither key nor conversation with its parent.
//
// A run is named by an unguessable minted token. It must be minted, not freely
// chosen, for the budget to mean anything: any client that knows a run's token
// can spend against and be gated by it (that is how a peer under its own key
// joins the run), so a guessable token would let one client poison or gate
// another's run. The orchestrator opens a run here over MCP, gets the token,
// and arranges for each agent it summons to carry it as a request header; the
// gateway records and gates by it (internal/httpapi/gateway, withinRunBudget).
//
// Held in memory like SessionBudgets, and for the same reason: these are a
// running orchestrator's ephemeral ceilings, cleared on restart, set again by
// the orchestrator. The window and the fail-open rule are the key budget's
// (budgets.go). A W3C traceparent trace id is recorded for grouping too, but it
// is not a mint — it has no entry here — so it is never gated, only summed.
type Runs struct {
	src RunSpender
	mu  sync.Mutex
	// runs is the registry, by token: each run's owner and budget,
	// authoritative in memory.
	runs map[string]*run
	// spent is the cached window spend per run, refreshed like the key
	// budget's.
	spent map[string]*budgetEntry
	now   func() time.Time
}

type run struct {
	owner  string // the key that opened it, for read-scoping run_usage
	budget int64  // 0 when the run groups but is not gated
	opened time.Time
}

// RunSpender reads what a run has spent since a moment, across every key that
// carries it. The store is one.
type RunSpender interface {
	RunSpend(ctx context.Context, runID string, since time.Time) (int64, error)
}

// NewRuns returns a registry reading run spend from src.
func NewRuns(src RunSpender) *Runs {
	return &Runs{src: src, runs: map[string]*run{}, spent: map[string]*budgetEntry{}, now: time.Now}
}

// Now is the registry's clock, for working out when a window ends.
func (r *Runs) Now() time.Time { return r.now() }

// mintToken makes an unguessable run id: 24 random bytes, so guessing one to
// join or gate another client's run is infeasible.
func mintToken() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return "run_" + hex.EncodeToString(b[:])
}

// Open mints a run owned by ownerKeyID with an initial budget (0 for none) and
// returns its token.
func (r *Runs) Open(ownerKeyID string, budget int64) string {
	if budget < 0 {
		budget = 0
	}
	token := mintToken()
	r.mu.Lock()
	r.runs[token] = &run{owner: ownerKeyID, budget: budget, opened: r.now()}
	r.mu.Unlock()
	return token
}

// SetBudget sets a run's budget, or clears it (leaving the run open to group)
// when tokens is zero or less. ok is false for a token that is not a live run.
// Clearing drops the cached spend so a later read is fresh against the new
// ceiling.
func (r *Runs) SetBudget(token string, tokens int64) bool {
	if tokens < 0 {
		tokens = 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[token]
	if !ok {
		return false
	}
	run.budget = tokens
	delete(r.spent, token)
	return true
}

// Close forgets a run: its token stops being a live mint, so later requests
// carrying it are no longer recorded as a run or gated. The rows already
// recorded keep their run id, so a reading of what the run spent still works.
func (r *Runs) Close(token string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.runs[token]; !ok {
		return false
	}
	delete(r.runs, token)
	delete(r.spent, token)
	return true
}

// Known reports whether a token is a live mint — whether the gateway should
// record and gate a request carrying it. A forged or closed token is not.
func (r *Runs) Known(token string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.runs[token]
	return ok
}

// Owner is the key that opened a run, and whether it is a live mint — so
// run_usage shows the whole cross-key run to its owner and only their own part
// to anyone else.
func (r *Runs) Owner(token string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.runs[token]; ok {
		return run.owner, true
	}
	return "", false
}

// RunInfo is one open run owned by a key: its token, its budget (0 when the run
// groups but is not gated) and when it opened. What run_list reports before it
// reads each run's spend.
type RunInfo struct {
	Token  string
	Budget int64
	Opened time.Time
}

// OwnedBy lists the live runs a key opened, newest first, so an orchestrator can
// find the runs it has open without having kept their tokens.
func (r *Runs) OwnedBy(ownerKeyID string) []RunInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []RunInfo
	for token, run := range r.runs {
		if run.owner == ownerKeyID {
			out = append(out, RunInfo{Token: token, Budget: run.budget, Opened: run.opened})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Opened.After(out[j].Opened) })
	return out
}

// Budget is a run's registered budget, or zero when it has none or is not a
// live mint — so a traceparent trace id, which is never minted, always reads as
// ungated here.
func (r *Runs) Budget(token string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.runs[token]; ok {
		return run.budget
	}
	return 0
}

// SpentBy reports a run's spend inside the window, reading through to the
// source when the cached figure has gone stale — the key budget's SpentBy, per
// run, across every key the run spans.
func (r *Runs) SpentBy(ctx context.Context, token string) (int64, error) {
	r.mu.Lock()
	now := r.now()
	if e, ok := r.spent[token]; ok && now.Sub(e.refreshed) < budgetFresh {
		tokens := e.tokens
		r.mu.Unlock()
		return tokens, nil
	}
	r.mu.Unlock()

	tokens, err := r.src.RunSpend(ctx, token, now.Add(-BudgetWindow))
	if err != nil {
		return 0, err
	}

	r.mu.Lock()
	r.spent[token] = &budgetEntry{tokens: tokens, refreshed: now}
	r.mu.Unlock()
	return tokens, nil
}

// Add credits a finished request to a run's cached spend, so a burst between
// refreshes is not let through on a reading taken half a minute ago. A no-op
// unless the run is tracked — most requests carry no run id, and a traceparent
// id has no entry here — so it is cheap for the rest.
func (r *Runs) Add(token string, tokens int64) {
	if tokens <= 0 {
		return
	}
	r.mu.Lock()
	if e, ok := r.spent[token]; ok {
		e.tokens += tokens
	}
	r.mu.Unlock()
}

// Sweep drops cached spend nothing has asked about for a while. The registry is
// authoritative and left alone: a run stays open until the orchestrator closes
// it, even when it has gone quiet.
func (r *Runs) Sweep(idle time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := r.now().Add(-idle)
	for k, e := range r.spent {
		if e.refreshed.Before(cutoff) {
			delete(r.spent, k)
		}
	}
}

// RunSweeper sweeps every interval until stop closes.
func (r *Runs) RunSweeper(stop <-chan struct{}, every, idle time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			r.Sweep(idle)
		}
	}
}
