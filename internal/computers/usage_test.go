package computers

import (
	"testing"
	"time"
)

func TestCodexHoldExpiresAndHistoryIsBounded(t *testing.T) {
	now := time.Unix(1800000000, 0)
	r := Record{State: OK}
	for i := 0; i < 110; i++ {
		now = now.Add(15 * time.Minute)
		u := &CodexUsage{Sampled: now.Unix(), Reached: true, Held: true, Windows: []UsageWindow{}, Expected: now.Add(time.Hour).Unix()}
		r.Seen = now
		for range 2 {
			r.applyUsage(now, Report{Codex: u, Session: "a"})
		}
	}
	if len(r.History) != 96 || r.HoldUntil(now) == 0 || r.HoldUntil(now.Add(QuietAfter)) != 0 {
		t.Fatal(len(r.History))
	}
	r.Seen = now.Add(20 * time.Minute)
	if r.HoldUntil(r.Seen) != 0 {
		t.Fatal("computer reports refreshed an old usage reading")
	}
	r.Seen = now
	r.Codex.Expected = now.Unix()
	if r.HoldUntil(now) != 0 {
		t.Fatal("past reset")
	}
	r.applyUsage(now, Report{Session: "b", Codex: r.Codex})
	if len(r.History) != 1 {
		t.Fatal("mixed logins")
	}
	r.applyUsage(now, Report{})
	if r.Codex != nil {
		t.Fatal("missing sample did not clear the warning")
	}
}

func TestFirstRecoveryReadingClearsCodexWait(t *testing.T) {
	now := time.Unix(1800000000, 0)
	r := Record{State: OK, Seen: now}
	held := Report{Session: "a", Codex: &CodexUsage{Sampled: now.Unix() - 900, Reached: true, Held: true, Expected: now.Unix() + 3600, Windows: []UsageWindow{}}}
	r.applyUsage(now, held)
	if r.HoldUntil(now) == 0 {
		t.Fatal("missing fresh hold")
	}
	r.applyUsage(now, Report{Session: "a", Codex: &CodexUsage{Sampled: now.Unix(), Windows: []UsageWindow{{Left: 100, Minutes: 300}}}})
	if r.HoldUntil(now) != 0 {
		t.Fatal("early recovery ignored")
	}
	r.applyUsage(now, held)
	if r.HoldUntil(now) != 0 {
		t.Fatal("old reading revived a hold")
	}
}

func TestClaudeUsageExpiresIndependentlyAndNeverHolds(t *testing.T) {
	now := time.Now()
	u := &ClaudeUsage{Sampled: now.Unix() - 3600, Windows: []ClaudeWindow{{Minutes: 300, Left: 0, Reset: now.Unix() + 60}, {Minutes: 10080, Left: 32.5, Reset: now.Unix() + 3600}}}
	r := Record{State: OK}
	r.Apply(now, Report{Claude: u}, false, nil)
	if v := r.View("desk"); v.Claude == nil || v.Claude.Sampled != u.Sampled || r.HoldUntil(now) != 0 || r.Held() {
		t.Fatal(v)
	}
	later := now.Add(time.Minute)
	r.Apply(later, Report{Claude: u}, false, nil)
	if r.Claude == nil || len(r.Claude.Windows) != 1 || r.Claude.Windows[0].Left != 32.5 || r.Claude.Sampled != u.Sampled {
		t.Fatal(r.Claude)
	}
	if u.Unexpired(now.Add(time.Hour)) != nil || u.Unexpired(now.Add(-2*time.Hour)) != nil {
		t.Fatal("expired or future sample")
	}
	u.Windows[1] = u.Windows[0]
	if u.Valid() {
		t.Fatal("duplicate window")
	}
}

func TestEarlierReadingFromNewLoginReplacesPreviousHold(t *testing.T) {
	now := time.Unix(1800000000, 0)
	r := Record{Seen: now}
	r.applyUsage(now, Report{Session: "a", Codex: &CodexUsage{Sampled: now.Unix(), Held: true, Reached: true, Windows: []UsageWindow{}}})
	u := &CodexUsage{Sampled: now.Unix() - 30, Windows: []UsageWindow{{Minutes: 300, Left: 100}}}
	r.applyUsage(now, Report{Session: "b", Codex: u})
	if r.Session != "b" || r.Codex == nil || r.Codex.Held || len(r.History) != 1 || r.History[0].Sampled != u.Sampled {
		t.Fatal("stale account retained")
	}
}

func TestClaudeSampleClockSkew(t *testing.T) {
	now := time.Unix(1800000000, 0)
	u := &ClaudeUsage{Sampled: now.Unix() + 60, Windows: []ClaudeWindow{{Minutes: 300, Left: 10, Reset: now.Unix() + 3600}}}
	if got := u.Unexpired(now); got == nil || got.Sampled != u.Sampled {
		t.Fatal("skew changed or hid the reading")
	}
	u.Sampled++
	if u.Unexpired(now) != nil {
		t.Fatal("accepted a sample beyond the skew limit")
	}
}
