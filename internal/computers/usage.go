package computers

import (
	"slices"
	"strconv"
	"time"
)

// WeeklyWarning is the percentage left at which coordinators are told.
const WeeklyWarning = 15

// CodexUsage carries no account identity. Times are Unix seconds, including
// the original sample time, which repeated computer reports must not renew.
type CodexUsage struct {
	Sampled    int64         `json:"sampled"`
	Windows    []UsageWindow `json:"windows"`
	Balance    string        `json:"balance,omitempty"`
	HasCredits bool          `json:"has_credits"`
	Unlimited  bool          `json:"unlimited"`
	Reached    bool          `json:"reached"`
	Held       bool          `json:"held"`
	Expected   int64         `json:"expected,omitempty"`
}

type UsageWindow struct {
	Minutes int64 `json:"minutes"`
	Left    int   `json:"left"`
	Reset   int64 `json:"reset,omitempty"`
}

func (u CodexUsage) Valid() bool {
	if u.Sampled <= 0 || u.Sampled > 253402300799 || u.Windows == nil || len(u.Windows) > 2 || u.Expected < 0 || u.Expected > 253402300799 || (u.Held && !u.Reached) {
		return false
	}
	if u.Balance != "" {
		v, err := strconv.ParseFloat(u.Balance, 64)
		if len(u.Balance) > 32 || err != nil || !(v >= 0 && v < 1e15) {
			return false
		}
	}
	for _, w := range u.Windows {
		if w.Minutes < 0 || w.Minutes > 525600 || w.Left < 0 || w.Left > 100 || w.Reset < 0 || w.Reset > 253402300799 {
			return false
		}
	}
	return true
}

// FreshUsage checks the reading and the reporting helper independently.
// Expiring a hold does not prove that Codex has usage again.
func (r Record) FreshUsage(now time.Time) bool {
	u := r.Codex
	return u != nil && u.Valid() && r.State != Off && r.State != Quiet && !now.Before(r.Seen) && now.Before(r.Seen.Add(QuietAfter)) && now.Unix() >= u.Sampled && now.Unix() < u.Sampled+20*60
}

// HoldUntil is when the evidence expires, not a promise of recovery.
func (r Record) HoldUntil(now time.Time) int64 {
	u := r.Codex
	if !r.FreshUsage(now) || !u.Held {
		return 0
	}
	until := min(r.Seen.Add(QuietAfter).Unix(), u.Sampled+20*60)
	if u.Expected != 0 {
		until = min(until, u.Expected)
	}
	if now.Unix() >= until {
		return 0
	}
	return until
}

// Keep one sample per quarter hour, replacing the most recent bucket on
// wake checks. A new login starts a new series. Missing data clears the
// current reading without turning an old reading into a fresh one.
func (r *Record) applyUsage(now time.Time, report Report) {
	u := report.Codex
	if report.Stopping || u == nil || u.Sampled > now.Unix()+60 || u.Sampled <= now.Unix()-86400 {
		r.Codex = nil
		r.CodexResets = nil
		return
	}
	if r.Session != report.Session {
		r.History = nil
	} else if n := len(r.History); n > 0 && r.History[n-1].Sampled > u.Sampled {
		return
	}
	r.Session = report.Session
	r.Codex = u
	r.CodexResets = report.CodexResets.Upcoming(now.Unix())
	r.History = slices.DeleteFunc(r.History, func(prev CodexUsage) bool {
		return prev.Sampled <= now.Unix()-86400 || prev.Sampled/900 == u.Sampled/900
	})
	r.History = append(r.History, *u)
	if len(r.History) > 96 {
		r.History = r.History[len(r.History)-96:]
	}
}
