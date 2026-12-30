package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// The account key stays on the PC. A random series ID, unrelated to the
// account, tells the server when to start a new history on this computer.
type usageSample struct {
	computers.CodexUsage
	Account string `json:"account"`
	Session string `json:"session"`
}

type usageReporter struct {
	latest atomic.Pointer[usageSample]
	// Only observe writes these fields, under the usage gate lock.
	account, series string
}

type accountReply struct {
	Account *struct{ Type, AccountID, ID, Email, WorkspaceName string }
}

func accountKey(call func(string, any, any) error) string {
	var reply accountReply
	if call("account/read", map[string]bool{"refreshToken": false}, &reply) != nil || reply.Account == nil {
		return ""
	}
	a := reply.Account
	id := a.AccountID
	if id == "" {
		id = a.ID
	}
	if id == "" {
		id = a.Email
	}
	if id == "" {
		return ""
	}
	key, _ := json.Marshal([]string{a.Type, id, a.WorkspaceName})
	digest := sha256.Sum256(key)
	return hex.EncodeToString(digest[:])
}

func readAccountUsage(call func(string, any, any) error) (codexUsage, error) {
	before := accountKey(call)
	var reply rateLimitsReply
	if err := call("account/rateLimits/read", nil, &reply); err != nil {
		return codexUsage{}, err
	}
	u := reply.usage()
	// Lack of identity prevents publication, never the gate's own usage check.
	if before != "" && before == accountKey(call) {
		u.account = before
		u.limits = &reply
	}
	return u, nil
}

func (r *usageReporter) observe(now time.Time, u codexUsage, spend bool) {
	if u.account == "" || u.limits == nil {
		r.latest.Store(nil)
		return
	}
	limits := u.limits.RateLimits
	sample := usageSample{Account: u.account, CodexUsage: computers.CodexUsage{
		Sampled: now.Unix(), Windows: []computers.UsageWindow{}, Reached: u.out, Held: u.out && !(spend && u.credits),
	}}
	if u.out && !u.resetsAt.IsZero() {
		sample.Expected = u.resetsAt.Unix()
	}
	for _, w := range []*rateWindow{limits.Primary, limits.Secondary} {
		if w == nil {
			continue
		}
		item := computers.UsageWindow{Left: max(0, 100-w.UsedPercent)}
		if w.WindowDurationMins != nil {
			item.Minutes = *w.WindowDurationMins
		}
		if w.ResetsAt != nil {
			item.Reset = *w.ResetsAt
		}
		sample.Windows = append(sample.Windows, item)
	}
	if credits := limits.Credits; credits != nil {
		sample.HasCredits, sample.Unlimited = credits.HasCredits, credits.Unlimited
		if credits.Balance != nil {
			sample.Balance = *credits.Balance
		}
	}
	if !sample.Valid() || len(sample.Windows) == 0 && !sample.Reached && limits.Credits == nil {
		r.latest.Store(nil)
		return
	}
	if r.account != sample.Account || r.series == "" {
		r.account, r.series = sample.Account, rand.Text()
	}
	sample.Session = r.series
	r.latest.Store(&sample)
}

func (r *usageReporter) attach(report *computers.Report) *usageSample {
	sample := r.latest.Load()
	if sample != nil && !report.Stopping {
		report.Codex = &sample.CodexUsage
		report.Session = sample.Session
	}
	return sample
}

// One poll per machine, even when no chat needs a wake. Keep disk access
// and computer health reports independent of the gate's network calls.
func (g *usageGate) watchUsage(ctx context.Context, path string) {
	for ctx.Err() == nil {
		g.mu.Lock()
		g.current(ctx, g.now())
		sample := g.reporter.latest.Load()
		// A wake may have refreshed the shared reading just before this poll.
		// Schedule from its actual time, so it cannot age by two intervals.
		next := g.readAt.Add(usageHeldRecheck)
		g.mu.Unlock()
		if sample != nil {
			if err := saveUsage(path, *sample); err != nil {
				log.Printf("codex usage history: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(time.Second, next.Sub(g.now()))):
		}
	}
}

func saveUsage(path string, sample usageSample) error {
	var history []usageSample
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &history); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	history = slices.DeleteFunc(history, func(h usageSample) bool {
		return h.Sampled <= sample.Sampled-90*86400 || h.Sampled/900 == sample.Sampled/900 && h.Account == sample.Account
	})
	history = append(history, sample)
	if len(history) > 90*96 {
		history = history[len(history)-90*96:]
	}
	return savePrivateJSON(path, history)
}
