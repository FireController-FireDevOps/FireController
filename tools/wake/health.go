package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// wakeFailureAlert is how long a worker's wakes must keep failing before the
// helper raises wake_failed. The helper is still retrying until then, and a
// Codex or helper restart takes far less.
const wakeFailureAlert = 10 * time.Minute

// wakeReporter is the login that reports a worker's wake problems: the worker's
// own, or the manager login that follows it.
type wakeReporter interface {
	ReportHealthIssue(ctx context.Context, key, worker, kind, state, detail, reference string) (client.HealthReport, error)
	ReportMissingWakeChat(ctx context.Context, key, worker string, claim client.WakeLocationClaim, lastTarget string) error
}

// reporter returns the login to report with and the worker to name; an empty
// worker means the login's own.
func (w *Worker) reporter() (wakeReporter, string) {
	if w.manager != nil {
		return w.manager, w.id
	}
	if c := w.client.Load(); c != nil {
		return c, ""
	}
	return nil, ""
}

// problems keeps at most one open problem per worker and kind and reports it
// to FireController's instance health issues (one open issue per worker and
// kind there too), so a failing or stuck wake is reported once and closed when
// a wake succeeds again. Kinds: wake_failed (wakes keep failing) and
// wake_stuck (a queued Codex wake not taken within stuck_minutes, as after
// Stop).
type problems struct {
	mu     sync.Mutex
	open   map[string]bool
	synced map[string]bool
	// failing holds when each worker's current run of failed wakes began. It is
	// kept here, not in the notifier, so a new claim doesn't restart the count.
	failing map[string]time.Time
}

func newProblems() *problems {
	return &problems{open: map[string]bool{}, synced: map[string]bool{}, failing: map[string]time.Time{}}
}

var openProblems = newProblems()

// wakeFailed counts a failed wake. It raises wake_failed once wakes have failed
// for wakeFailureAlert, or at once for a permanent error even if a routine will retry.
func (p *problems) wakeFailed(w *Worker, now time.Time, retrying bool, detail string) {
	p.mu.Lock()
	since, ok := p.failing[w.problemKey()]
	if !ok {
		since = now
		p.failing[w.problemKey()] = since
	}
	p.mu.Unlock()
	failed := now.Sub(since)
	if retrying && failed < wakeFailureAlert {
		return
	}
	if retrying {
		detail = fmt.Sprintf("wakes have failed for %d minutes: %s", int(failed.Minutes()), detail)
	}
	p.raise(w, "wake_failed", detail)
}

// wakeIdle ends a run of failures without a delivered wake: the chat holds an
// earlier wake, or nothing is left to wake it for. An open problem stays open.
func (p *problems) wakeIdle(w *Worker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.failing, w.problemKey())
}

func (p *problems) wakeDelivered(w *Worker) bool {
	p.wakeIdle(w)
	return p.resolve(w, "wake_failed")
}

func (p *problems) raise(w *Worker, kind, detail string) {
	p.mu.Lock()
	key := w.problemKey() + "/" + kind
	already := p.open[key]
	delete(p.synced, key)
	p.open[key] = true
	p.mu.Unlock()
	if already {
		return
	}
	log.Printf("PROBLEM open: worker %s %s: %s", w.name(), kind, detail)
	if !report(w, kind, "open", detail) {
		// Not recorded, such as while the service restarts: the next failure
		// reports it again.
		p.mu.Lock()
		delete(p.open, key)
		p.mu.Unlock()
	}
}

// resolve clears an open problem. The first resolve for a worker after the
// helper starts is always sent, so an issue left open by an earlier helper run
// is closed too.
func (p *problems) resolve(w *Worker, kind string) bool {
	return p.resolveIssue(w, kind, false)
}

func (p *problems) resolveIssue(w *Worker, kind string, retry bool) bool {
	p.mu.Lock()
	key := w.problemKey() + "/" + kind
	wasOpen, synced := p.open[key], p.synced[key]
	if retry && wasOpen {
		// A newer alert supersedes the old recovery.
		p.mu.Unlock()
		return true
	}
	delete(p.open, key)
	p.synced[key] = true
	p.mu.Unlock()
	if !wasOpen && synced {
		return true
	}
	if wasOpen {
		log.Printf("PROBLEM resolved: worker %s %s", w.name(), kind)
	}
	if !report(w, kind, "resolved", "") {
		p.mu.Lock()
		delete(p.synced, key)
		p.mu.Unlock()
		return false
	}
	return true
}

// report says whether FireController recorded the problem's state.
func report(w *Worker, kind, state, detail string) bool {
	// The caller holds the activity slot for the whole wake or report.
	c, worker := w.reporter()
	if c == nil {
		log.Printf("worker %s: health report %s %s skipped: not connected", w.name(), kind, state)
		return false
	}
	// JSON would expand a partial rune at the byte limit into U+FFFD.
	detail = strings.ToValidUTF8(detail[:min(len(detail), 2000)], "")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	key := fmt.Sprintf("fc-wake-%s-%s-%d", kind, state, time.Now().UnixNano())
	if _, err := c.ReportHealthIssue(ctx, key, worker, kind, state, detail, ""); err != nil {
		log.Printf("worker %s: health report %s %s failed: %s", w.name(), kind, state, describe(err))
		return false
	}
	return true
}
