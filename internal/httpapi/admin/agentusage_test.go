package admin

import (
	"strings"
	"testing"
	"time"
)

// Worked by hand. Claude's pool is two accounts: A at 60% of its 5-hour
// window and 30% of its 7-day, k1 three quarters of what the gateway sent it
// this period; B at 100% of its 5-hour (full) and 10% of its 7-day, none of
// it k1. A third, switched-off account is no part of the pool.
//
//	used   5h (60+100)/2 = 80      7d (30+10)/2 = 20
//	spent  5h 0.75*60/2  = 22.5    7d 0.5*30/2  = 7.5
//
// Since the moment, k1 sent A 100 of its 300 weighted tokens in the 5-hour
// period: 100/400 of A's 60 points is 15, a pool's 7.5.
func TestUsageOfWorkedByHand(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	soon, later := now.Add(90*time.Minute), now.Add(3*time.Hour)
	accounts := []accountWindows{
		{id: "a", provider: "anthropic", util5: 60, util7: 30, has5: true, reset5: later, readAt: now.Add(-2 * time.Minute),
			weight5: map[string]float64{"k1": 300, "k2": 100},
			weight7: map[string]float64{"k1": 100, "k2": 100}},
		{id: "b", provider: "anthropic", util5: 100, util7: 10, has5: true, reset5: soon, readAt: now.Add(-5 * time.Minute),
			weight5: map[string]float64{"k2": 50},
			weight7: map[string]float64{"k2": 50}},
		{id: "off", provider: "anthropic", util5: 0, util7: 0, has5: true, disabled: true,
			weight5: map[string]float64{"k1": 1000}, weight7: map[string]float64{"k1": 1000}},
		{id: "c", provider: "openai", util5: 40, util7: 50, has5: true,
			weight5: map[string]float64{"k1": 10}, weight7: map[string]float64{"k1": 10}},
	}
	since := now.Add(-time.Hour)
	u := usageOf("k1", accounts, since, map[string]float64{"a": 100, "c": 10}, map[string]float64{"a": 50, "c": 10}, now)

	if len(u.Providers) != 2 || u.Providers[0].Provider != "anthropic" || u.Providers[0].Title != "Claude" ||
		u.Providers[0].Accounts != 2 || u.Providers[1].Provider != "openai" {
		t.Fatalf("providers = %+v", u.Providers)
	}
	c := u.Providers[0]
	if !c.ReadAt.Equal(now.Add(-5 * time.Minute)) {
		t.Errorf("read at %v, want the older poll", c.ReadAt)
	}
	f := c.FiveHour
	if f.Used != 80 || f.AtLimit != 1 || !f.ResetsAt.Equal(soon) || f.Spent != 22.5 || *f.SpentSince != 7.5 {
		t.Errorf("claude 5h = %+v (since %v)", f, *f.SpentSince)
	}
	s := c.SevenDay
	if s.Used != 20 || s.AtLimit != 0 || s.ResetsAt != nil || s.Spent != 7.5 || *s.SpentSince != 3.8 {
		t.Errorf("claude 7d = %+v (since %v)", s, *s.SpentSince)
	}
	// All of ChatGPT's traffic is k1's, and all of it since the moment.
	if o := u.Providers[1].FiveHour; o.Used != 40 || o.Spent != 40 || *o.SpentSince != 40 {
		t.Errorf("openai 5h = %+v", o)
	}

	// Thresholds: the highest crossed, once, as a sentence.
	got := u.alerts([]float64{50, 80, 95}, []float64{5})
	want := []string{
		"Claude's 5-hour window is 80.0% used, past 80%; it resets in 1h30m0s.",
		"This client spent an estimated 7.5% of Claude's 5-hour window since 2026-12-14T11:00:00Z, past 5%.",
		"This client spent an estimated 40.0% of ChatGPT's 5-hour window since 2026-12-14T11:00:00Z, past 5%.",
		"ChatGPT's 7-day window is 50.0% used, past 50%.",
		"This client spent an estimated 50.0% of ChatGPT's 7-day window since 2026-12-14T11:00:00Z, past 5%.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("alerts:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if a := u.alerts(nil, nil); a == nil || len(a) != 0 {
		t.Errorf("no thresholds: %v", a)
	}

	// No moment: no since figures, and spent_at is against the period.
	u = usageOf("k1", accounts, time.Time{}, nil, nil, now)
	if u.Since != nil || u.Providers[0].FiveHour.SpentSince != nil {
		t.Errorf("without since: %+v", u.Providers[0].FiveHour)
	}
	if a := u.alerts(nil, []float64{20}); len(a) != 3 || !strings.Contains(a[0], "22.5% of Claude's 5-hour window in the current period") {
		t.Errorf("spent in the period: %v", a)
	}
}
