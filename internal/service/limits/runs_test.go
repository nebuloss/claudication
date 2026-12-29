package limits

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunSpend answers RunSpend from a map keyed by run id, and counts reads.
type fakeRunSpend struct {
	mu     sync.Mutex
	spent  map[string]int64
	reads  int
	err    error
	lastAt time.Time
}

func (f *fakeRunSpend) RunSpend(_ context.Context, runID string, since time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.lastAt = since
	if f.err != nil {
		return 0, f.err
	}
	return f.spent[runID], nil
}

// A minted token is unguessable and distinct, carries its owner and budget, and
// a token that was never minted is unknown.
func TestRunMintAndRegistry(t *testing.T) {
	r := NewRuns(&fakeRunSpend{})
	a := r.Open("k1", 1000)
	b := r.Open("k2", 0)
	if a == b || !strings.HasPrefix(a, "run_") || len(a) < 20 {
		t.Fatalf("tokens not unguessable and distinct: %q %q", a, b)
	}
	if !r.Known(a) || !r.Known(b) {
		t.Error("a minted run is not known")
	}
	if r.Known("run_forged") || r.Budget("run_forged") != 0 {
		t.Error("an unminted token is known or has a budget")
	}
	if owner, ok := r.Owner(a); !ok || owner != "k1" {
		t.Errorf("owner of a = %q, %v; want k1", owner, ok)
	}
	if r.Budget(a) != 1000 || r.Budget(b) != 0 {
		t.Errorf("budgets: a=%d b=%d", r.Budget(a), r.Budget(b))
	}

	// SetBudget changes a live run and refuses an unknown token.
	if !r.SetBudget(b, 500) || r.Budget(b) != 500 {
		t.Error("SetBudget did not set a live run")
	}
	if !r.SetBudget(b, 0) || r.Budget(b) != 0 {
		t.Error("SetBudget 0 did not clear the budget")
	}
	if r.Known(b) == false {
		t.Error("clearing the budget closed the run; it should still group")
	}
	if r.SetBudget("run_forged", 10) {
		t.Error("SetBudget accepted an unminted token")
	}

	// Close forgets it: no longer known, so a later request carrying it is not
	// gated; the spend already recorded is the store's, untouched.
	if !r.Close(a) || r.Known(a) {
		t.Error("Close did not forget the run")
	}
	if _, ok := r.Owner(a); ok {
		t.Error("a closed run still names an owner")
	}
	if r.Close(a) {
		t.Error("Close of an already-closed run reported success")
	}
}

// Spend caches, credits between refreshes, reads the rolling window, and sums
// whatever the source says across keys — the key budget's behaviour, per run.
func TestRunSpendCache(t *testing.T) {
	src := &fakeRunSpend{spent: map[string]int64{"run_x": 100}}
	r := NewRuns(src)
	ctx := context.Background()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return at }

	if got, err := r.SpentBy(ctx, "run_x"); err != nil || got != 100 {
		t.Fatalf("first read = %d, %v; want 100", got, err)
	}
	if want := at.Add(-BudgetWindow); !src.lastAt.Equal(want) {
		t.Errorf("read since %s, want the rolling window %s", src.lastAt, want)
	}
	r.Add("run_x", 400)
	if got, _ := r.SpentBy(ctx, "run_x"); got != 500 || src.reads != 1 {
		t.Errorf("cached figure = %d after %d reads, want 500 after 1", got, src.reads)
	}
	// Add is a no-op for a run nothing has read.
	r.Add("run_unread", 9)
	if len(r.spent) != 1 {
		t.Error("crediting an unread run created an entry")
	}
}

// A read error is reported, not cached.
func TestRunSpendReadErrorNotCached(t *testing.T) {
	src := &fakeRunSpend{err: errors.New("database is closed")}
	r := NewRuns(src)
	if _, err := r.SpentBy(context.Background(), "run_x"); err == nil {
		t.Fatal("error swallowed")
	}
	src.err = nil
	src.spent = map[string]int64{"run_x": 7}
	if got, err := r.SpentBy(context.Background(), "run_x"); err != nil || got != 7 {
		t.Errorf("after recovery = %d, %v; want 7", got, err)
	}
}

// Sweep drops idle spend but keeps the registry: a run stays open until closed.
func TestRunSweep(t *testing.T) {
	src := &fakeRunSpend{spent: map[string]int64{}}
	r := NewRuns(src)
	token := r.Open("k", 1000)
	src.spent[token] = 10
	if _, err := r.SpentBy(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	r.spent[token].refreshed = time.Now().Add(-2 * time.Hour)
	r.Sweep(time.Hour)
	if len(r.spent) != 0 {
		t.Error("an idle spend entry was kept")
	}
	if !r.Known(token) || r.Budget(token) != 1000 {
		t.Error("Sweep dropped the run; the registry is authoritative")
	}
}
