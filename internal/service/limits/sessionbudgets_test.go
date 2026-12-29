package limits

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeSessionSpend answers SessionSpend from a map keyed by key id and
// conversation id, and counts the reads.
type fakeSessionSpend struct {
	mu     sync.Mutex
	spent  map[string]int64
	reads  int
	err    error
	lastAt time.Time
}

func (f *fakeSessionSpend) SessionSpend(_ context.Context, keyID, conv string, since time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.lastAt = since
	if f.err != nil {
		return 0, f.err
	}
	return f.spent[sessionKey(keyID, conv)], nil
}

// The registry is the orchestrator's to set and read, per session, and clears
// to nothing.
func TestSessionBudgetRegistry(t *testing.T) {
	b := NewSessionBudgets(&fakeSessionSpend{})
	if b.Budget("k", "s1") != 0 {
		t.Error("an unset session has no budget")
	}
	b.Set("k", "s1", 1000)
	b.Set("k", "s2", 2000)
	b.Set("other", "s1", 9) // another key's, must not leak into k's
	if b.Budget("k", "s1") != 1000 || b.Budget("k", "s2") != 2000 {
		t.Errorf("budgets: s1=%d s2=%d", b.Budget("k", "s1"), b.Budget("k", "s2"))
	}
	of := b.BudgetsOf("k")
	if len(of) != 2 || of["s1"] != 1000 || of["s2"] != 2000 {
		t.Errorf("BudgetsOf(k) = %v", of)
	}
	// Clearing with zero removes it.
	b.Set("k", "s1", 0)
	if b.Budget("k", "s1") != 0 {
		t.Error("a cleared session still has a budget")
	}
	if of := b.BudgetsOf("k"); len(of) != 1 {
		t.Errorf("after clear BudgetsOf(k) = %v", of)
	}
}

// Spend caches, credits between refreshes, and reads the rolling window — the
// key budget's behaviour, per session.
func TestSessionBudgetSpendCache(t *testing.T) {
	src := &fakeSessionSpend{spent: map[string]int64{sessionKey("k", "s"): 100}}
	b := NewSessionBudgets(src)
	ctx := context.Background()

	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return at }
	if got, err := b.SpentBy(ctx, "k", "s"); err != nil || got != 100 {
		t.Fatalf("first read = %d, %v; want 100", got, err)
	}
	if want := at.Add(-BudgetWindow); !src.lastAt.Equal(want) {
		t.Errorf("read since %s, want the rolling window %s", src.lastAt, want)
	}
	b.Add("k", "s", 400)
	if got, _ := b.SpentBy(ctx, "k", "s"); got != 500 {
		t.Errorf("cached figure = %d, want 500", got)
	}
	if src.reads != 1 {
		t.Errorf("reads = %d, want 1: a fresh figure must not re-query", src.reads)
	}
	// Setting the budget again drops the cached spend, so the next check reads
	// fresh against the new ceiling.
	b.Set("k", "s", 9999)
	if got, _ := b.SpentBy(ctx, "k", "s"); got != 100 {
		t.Errorf("after Set = %d, want a fresh read of 100", got)
	}
}

// A read error is reported, not cached.
func TestSessionBudgetReadErrorNotCached(t *testing.T) {
	src := &fakeSessionSpend{err: errors.New("database is closed")}
	b := NewSessionBudgets(src)
	if _, err := b.SpentBy(context.Background(), "k", "s"); err == nil {
		t.Fatal("error swallowed")
	}
	src.err = nil
	src.spent = map[string]int64{sessionKey("k", "s"): 7}
	if got, err := b.SpentBy(context.Background(), "k", "s"); err != nil || got != 7 {
		t.Errorf("after recovery = %d, %v; want 7", got, err)
	}
}

// Add ignores nothing and sessions never read; Sweep drops idle spend but
// keeps the registry.
func TestSessionBudgetAddAndSweep(t *testing.T) {
	b := NewSessionBudgets(&fakeSessionSpend{spent: map[string]int64{sessionKey("k", "s"): 10}})
	b.Add("k", "never-read", 100)
	if len(b.spent) != 0 {
		t.Error("crediting an unread session created an entry")
	}
	b.Set("k", "s", 50)
	if _, err := b.SpentBy(context.Background(), "k", "s"); err != nil {
		t.Fatal(err)
	}
	b.spent[sessionKey("k", "s")].refreshed = time.Now().Add(-2 * time.Hour)
	b.Sweep(time.Hour)
	if len(b.spent) != 0 {
		t.Error("an idle spend entry was kept")
	}
	if b.Budget("k", "s") != 50 {
		t.Error("Sweep dropped a registered budget; the registry is authoritative")
	}
}
