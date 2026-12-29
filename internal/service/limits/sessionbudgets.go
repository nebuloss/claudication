package limits

import (
	"context"
	"sync"
	"time"
)

// SessionBudgets is a per-session token budget: a ceiling an orchestrator sets
// on one of its client's sessions (a conversation under one key), beside the
// key's own budget. Where the key budget is the operator's durable ceiling on
// a whole client, these are a running orchestrator's ephemeral ceilings on the
// agents it manages — so the registry is held in memory, not the database, and
// is cleared when the gateway restarts. The orchestrator sets them again; the
// key budget bounds spending regardless.
//
// The window and the fail-open rule are the key budget's (budgets.go): a
// session may overshoot by one request, since a request's cost is known only
// once served, and a database it cannot read stops counting rather than
// serving.
type SessionBudgets struct {
	src SessionSpender
	mu  sync.Mutex
	// budget is the registry: the ceiling set for each session, authoritative
	// in memory. Keyed by key id and conversation id together.
	budget map[string]int64
	// spent is the cached window spend, refreshed like the key budget's.
	spent map[string]*budgetEntry
	now   func() time.Time
}

// SessionSpender reads what one of a key's sessions has spent since a moment.
// The store is one.
type SessionSpender interface {
	SessionSpend(ctx context.Context, keyID, conversationID string, since time.Time) (int64, error)
}

// NewSessionBudgets returns a tracker reading session spend from src.
func NewSessionBudgets(src SessionSpender) *SessionBudgets {
	return &SessionBudgets{src: src, budget: map[string]int64{}, spent: map[string]*budgetEntry{}, now: time.Now}
}

// sessionKey joins a key id and a conversation id into one map key. A NUL
// cannot appear in either (one is a credential id, the other a header value
// the dialects clean), so the join is unambiguous.
func sessionKey(keyID, conversationID string) string { return keyID + "\x00" + conversationID }

// Now is the tracker's clock, for working out when a window ends.
func (b *SessionBudgets) Now() time.Time { return b.now() }

// Set registers a session's budget, or clears it when tokens is zero or less.
// Clearing drops the cached spend too, so a later Set does not read a stale
// figure.
func (b *SessionBudgets) Set(keyID, conversationID string, tokens int64) {
	k := sessionKey(keyID, conversationID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if tokens <= 0 {
		delete(b.budget, k)
		delete(b.spent, k)
		return
	}
	b.budget[k] = tokens
	// Drop any cached spend so the next check reads it fresh against the new
	// ceiling rather than trusting a figure taken before it was set.
	delete(b.spent, k)
}

// Budget is a session's registered budget, or zero when it has none.
func (b *SessionBudgets) Budget(keyID, conversationID string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.budget[sessionKey(keyID, conversationID)]
}

// BudgetsOf is a key's session budgets, by conversation id — what the agents
// tool shows beside each session.
func (b *SessionBudgets) BudgetsOf(keyID string) map[string]int64 {
	prefix := keyID + "\x00"
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]int64{}
	for k, tokens := range b.budget {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			out[k[len(prefix):]] = tokens
		}
	}
	return out
}

// SpentBy reports a session's spend inside the window, reading through to the
// source when the cached figure has gone stale — the key budget's SpentBy, per
// session.
func (b *SessionBudgets) SpentBy(ctx context.Context, keyID, conversationID string) (int64, error) {
	k := sessionKey(keyID, conversationID)
	b.mu.Lock()
	now := b.now()
	if e, ok := b.spent[k]; ok && now.Sub(e.refreshed) < budgetFresh {
		tokens := e.tokens
		b.mu.Unlock()
		return tokens, nil
	}
	b.mu.Unlock()

	tokens, err := b.src.SessionSpend(ctx, keyID, conversationID, now.Add(-BudgetWindow))
	if err != nil {
		return 0, err
	}

	b.mu.Lock()
	b.spent[k] = &budgetEntry{tokens: tokens, refreshed: now}
	b.mu.Unlock()
	return tokens, nil
}

// Add credits a finished request to a session's cached spend, so a burst
// between refreshes is not let through on a reading taken half a minute ago.
// A no-op unless the session is being tracked — most requests name a session
// with no budget, and keep none here.
func (b *SessionBudgets) Add(keyID, conversationID string, tokens int64) {
	if tokens <= 0 {
		return
	}
	k := sessionKey(keyID, conversationID)
	b.mu.Lock()
	if e, ok := b.spent[k]; ok {
		e.tokens += tokens
	}
	b.mu.Unlock()
}

// Sweep drops cached spend nothing has asked about for a while. The registry
// is authoritative and left alone: a budget stays set until the orchestrator
// clears it, even on a session that has gone quiet.
func (b *SessionBudgets) Sweep(idle time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cutoff := b.now().Add(-idle)
	for k, e := range b.spent {
		if e.refreshed.Before(cutoff) {
			delete(b.spent, k)
		}
	}
}

// RunSweeper sweeps every interval until stop closes.
func (b *SessionBudgets) RunSweeper(stop <-chan struct{}, every, idle time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			b.Sweep(idle)
		}
	}
}
