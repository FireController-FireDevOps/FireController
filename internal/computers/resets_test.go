package computers

import (
	"testing"
	"time"
)

func TestExpectedResetsExpireWithoutChangingAvailability(t *testing.T) {
	now := time.Now()
	sec := now.Unix()
	extra := &ExpectedResets{Weekly: sec - 10, Extra: []int64{sec - 1, sec, sec + 100}}
	r := Record{CodexResets: extra, ClaudeResets: extra, State: OK}
	view := r.View("desk")
	for _, v := range []*ExpectedResets{view.CodexResets, view.ClaudeResets} {
		if v == nil || v.Weekly != 0 || len(v.Extra) != 1 || v.Extra[0] != sec+100 {
			t.Fatal(v)
		}
	}
	if r.HoldUntil(now) != 0 || r.Codex != nil || r.Claude != nil || len(extra.Extra) != 3 {
		t.Fatal("expectations changed readings")
	}
	if extra.Upcoming(sec+100) != nil {
		t.Fatal("expired time retained")
	}
	for _, bad := range []ExpectedResets{{Weekly: -1}, {Extra: []int64{0}}, {Extra: []int64{9, 8}}, {Extra: []int64{1, 1}}, {Extra: []int64{253402300800}}} {
		if bad.Valid() {
			t.Fatal(bad)
		}
	}
}

func TestExpectedResetChangesWithAccountAndNeverReleasesAHold(t *testing.T) {
	now := time.Now()
	sec := now.Unix()
	u := &CodexUsage{Sampled: sec, Windows: []UsageWindow{}, Reached: true, Held: true}
	r := Record{State: OK, Seen: now}
	r.applyUsage(now, Report{Session: "one", Codex: u, CodexResets: &ExpectedResets{Weekly: sec + 10}})
	if r.CodexResets == nil || r.HoldUntil(now) <= sec+10 {
		t.Fatal("expected reset released a real hold")
	}
	r.applyUsage(now, Report{Session: "two", Codex: u})
	if r.CodexResets != nil {
		t.Fatal("carried across login")
	}
}
