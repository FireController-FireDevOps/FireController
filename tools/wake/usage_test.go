package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// Synthetic exhausted weekly allowance with no extra credits.
const usedUpReply = `{"rateLimits":{"limitId":"example","primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":1800000000},"secondary":null,"credits":{"hasCredits":false,"unlimited":false,"balance":"0"},"planType":"example","rateLimitReachedType":"weekly"}}`

func parseUsage(t *testing.T, reply string) codexUsage {
	t.Helper()
	var r rateLimitsReply
	if err := json.Unmarshal([]byte(reply), &r); err != nil {
		t.Fatal(err)
	}
	return r.usage()
}

func TestCodexUsageReading(t *testing.T) {
	u := parseUsage(t, usedUpReply)
	if !u.out || u.credits || u.weeklyLeft != 0 || !u.resetsAt.Equal(time.Unix(1800000000, 0)) || !u.weeklyResets.Equal(u.resetsAt) {
		t.Fatalf("used up: %+v", u)
	}
	u = parseUsage(t, `{"rateLimits":{"primary":{"usedPercent":86,"windowDurationMins":10080,"resetsAt":1800000000},"secondary":{"usedPercent":20,"windowDurationMins":300,"resetsAt":1798000000},"credits":{"hasCredits":true,"unlimited":false,"balance":"12.5"}}}`)
	if u.out || !u.credits || u.weeklyLeft != 14 {
		t.Fatalf("low: %+v", u)
	}
	// The five-hour window running out holds wakes too, until it resets.
	u = parseUsage(t, `{"rateLimits":{"primary":{"usedPercent":40,"windowDurationMins":10080,"resetsAt":1800000000},"secondary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1798000000}}}`)
	if !u.out || !u.resetsAt.Equal(time.Unix(1798000000, 0)) || u.weeklyLeft != 60 {
		t.Fatalf("five hours used: %+v", u)
	}
	// The backend's own answer wins over the percentages.
	u = parseUsage(t, `{"ordinaryUsageAllowed":true,"rateLimits":{"primary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":1800000000}}}`)
	if u.out {
		t.Fatalf("allowed: %+v", u)
	}
	u = parseUsage(t, `{"ordinaryUsageAllowed":false,"rateLimits":{"primary":{"usedPercent":90,"windowDurationMins":10080,"resetsAt":1800000000}}}`)
	if !u.out || !u.resetsAt.Equal(time.Unix(1800000000, 0)) {
		t.Fatalf("not allowed: %+v", u)
	}
}

type usageRig struct {
	gate    *usageGate
	now     time.Time
	usage   codexUsage
	readErr error
	reads   int
	sent    []string
	config  *Config
	pending []func()
}

func newUsageRig(t *testing.T) (*usageRig, func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cursors.json")
	r := &usageRig{now: time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC), config: &Config{Host: "pc"}}
	restart := func() {
		g := newUsageGate(r.config, openCursorStore(path))
		g.now = func() time.Time { return r.now }
		g.read = func(context.Context) (codexUsage, error) { r.reads++; return r.usage, r.readErr }
		g.lookup = func(context.Context) ([]outageChat, error) {
			return []outageChat{{Kind: "claude", Host: "pc", Target: "coord"}, {Kind: "codex", Host: "pc", Target: "codex-coord"}}, nil
		}
		g.send = func(_ context.Context, _ *Config, l client.WakeLocation, text string) error {
			what := "other"
			switch {
			case strings.Contains(text, "out of usage"):
				what = "out"
			case strings.Contains(text, "usage again"):
				what = "back"
			case strings.Contains(text, "usage left"):
				what = "low"
			}
			r.sent = append(r.sent, l.Target+" "+what)
			return nil
		}
		// Tests that watch a turn set their own; none reaches a real Codex.
		g.turn = func(context.Context, string, int64) (codexTurn, error) { return codexTurn{}, errors.New("no chat") }
		g.queued = func(context.Context, string) (bool, error) { return false, nil }
		g.background = func(send func()) { r.pending = append(r.pending, send) }
		r.gate = g
	}
	restart()
	return r, restart
}

func (r *usageRig) out(resets time.Time) {
	r.usage = codexUsage{out: true, resetsAt: resets, weeklyLeft: 0, weeklyResets: resets}
}

func (r *usageRig) fine(left int) {
	r.usage = codexUsage{weeklyLeft: left, weeklyResets: r.now.Add(7 * 24 * time.Hour)}
}

func (r *usageRig) admit(t *testing.T, chat string) time.Duration {
	t.Helper()
	wait := r.gate.admit(t.Context(), chat)
	r.sendNotices()
	return wait
}

// sendNotices runs the notice senders that admissions started.
func (r *usageRig) sendNotices() {
	for len(r.pending) > 0 {
		send := r.pending[0]
		r.pending = r.pending[1:]
		send()
	}
}

func (r *usageRig) takeSent() string {
	sent := strings.Join(r.sent, ", ")
	r.sent = nil
	return sent
}

func TestUsageHoldTellsOnceAndNoticesEarlyReset(t *testing.T) {
	r, restart := newUsageRig(t)
	resets := r.now.Add(5 * 24 * time.Hour)
	r.out(resets)
	if wait := r.admit(t, "a"); wait != usageHeldRecheck {
		t.Fatalf("held wait = %v, want %v", wait, usageHeldRecheck)
	}
	// Only the coordinator outside Codex can read the notice now.
	if got := r.takeSent(); got != "coord out" {
		t.Fatalf("first hold told %q", got)
	}
	r.now = r.now.Add(time.Minute)
	if wait := r.admit(t, "b"); wait <= 0 || r.takeSent() != "" || r.reads != 1 {
		t.Fatalf("second chat: wait %v, reads %d", wait, r.reads)
	}
	// A restart neither repeats the notice nor forgets the held chats.
	restart()
	if wait := r.admit(t, "a"); wait <= 0 || r.takeSent() != "" {
		t.Fatalf("after restart: wait %v", wait)
	}
	if len(r.gate.state.Waiting) != 2 {
		t.Fatalf("waiting = %+v", r.gate.state.Waiting)
	}
	reads := r.reads
	r.now = r.now.Add(10 * time.Minute)
	r.admit(t, "a")
	if r.reads != reads {
		t.Fatal("read again before 15 minutes")
	}
	// Usage comes back days early; the next 15-minute reading sees it.
	r.fine(100)
	r.now = r.now.Add(5 * time.Minute)
	if wait := r.admit(t, "a"); wait != 0 {
		t.Fatalf("after early reset: wait %v", wait)
	}
	if got := r.takeSent(); got != "coord back" {
		t.Fatalf("back told %q", got)
	}
	if !r.gate.state.HeldSince.IsZero() || len(r.gate.state.Told) != 0 {
		t.Fatalf("state after back: %+v", r.gate.state)
	}
}

func TestUsageHoldRereadsAtTheReset(t *testing.T) {
	r, _ := newUsageRig(t)
	r.out(r.now.Add(10 * time.Minute))
	if wait := r.admit(t, "a"); wait != 10*time.Minute+5*time.Second {
		t.Fatalf("wait to reset = %v", wait)
	}
	r.now = r.now.Add(10*time.Minute + 5*time.Second)
	reads := r.reads
	r.admit(t, "a")
	if r.reads != reads+1 {
		t.Fatal("not read again at the reset")
	}
}

func TestUsageReleaseIsStagedOldestFirst(t *testing.T) {
	r, _ := newUsageRig(t)
	r.out(r.now.Add(time.Hour))
	for _, chat := range []string{"c1", "c2", "c3", "c4", "c5"} {
		r.admit(t, chat)
		r.now = r.now.Add(time.Second)
	}
	// Held chats ask again at least every 15 minutes.
	for range 3 {
		r.now = r.now.Add(15 * time.Minute)
		for _, chat := range []string{"c1", "c2", "c3", "c4", "c5"} {
			r.admit(t, chat)
		}
	}
	r.now = r.now.Add(15 * time.Minute)
	r.fine(100)
	// The youngest asks first and waits behind the three oldest.
	if wait := r.admit(t, "c5"); wait <= 0 {
		t.Fatal("youngest went first")
	}
	for _, chat := range []string{"c2", "c1", "c3"} {
		if wait := r.admit(t, chat); wait != 0 {
			t.Fatalf("%s held: %v", chat, wait)
		}
	}
	if wait := r.admit(t, "c5"); wait <= 0 {
		t.Fatal("c5 went before c4")
	}
	if wait := r.admit(t, "c4"); wait <= 0 || wait > releaseEvery {
		t.Fatalf("c4 wait = %v", wait)
	}
	// A released chat with a second wake is not held again.
	if wait := r.admit(t, "c1"); wait != 0 {
		t.Fatalf("released chat held: %v", wait)
	}
	r.now = r.now.Add(releaseEvery)
	if r.admit(t, "c5") <= 0 || r.admit(t, "c4") != 0 {
		t.Fatal("second slot not c4")
	}
	r.now = r.now.Add(releaseEvery)
	if wait := r.admit(t, "c5"); wait != 0 {
		t.Fatalf("third slot: %v", wait)
	}
	if !r.gate.state.BackSince.IsZero() || len(r.gate.state.Waiting) != 0 {
		t.Fatalf("release not finished: %+v", r.gate.state)
	}
	// A new wake after the release goes at once.
	if wait := r.admit(t, "c9"); wait != 0 {
		t.Fatalf("after release: %v", wait)
	}
}

func TestUsageReleasePassesOverChatsThatStoppedAsking(t *testing.T) {
	r, _ := newUsageRig(t)
	r.out(r.now.Add(time.Hour))
	for _, chat := range []string{"gone1", "gone2", "gone3", "live"} {
		r.admit(t, chat)
	}
	r.now = r.now.Add(time.Hour)
	r.fine(100)
	if wait := r.admit(t, "live"); wait != 0 {
		t.Fatalf("live chat held behind chats nobody asks for: %v", wait)
	}
	if !r.gate.state.BackSince.IsZero() {
		t.Fatal("release not finished")
	}
}

func TestUsageUnreadableWakesAsNormal(t *testing.T) {
	r, _ := newUsageRig(t)
	r.readErr = errors.New("no shared Codex app-server")
	if wait := r.admit(t, "a"); wait != 0 || r.takeSent() != "" {
		t.Fatalf("unreadable held %v", wait)
	}
}

func TestUsageReadFailureDuringHold(t *testing.T) {
	for _, reset := range []bool{false, true} {
		r, restart := newUsageRig(t)
		until := r.now.Add(2 * time.Hour)
		r.out(until)
		r.admit(t, "a")
		r.takeSent()
		r.now = r.now.Add(usageHeldRecheck)
		if reset {
			restart()
		}
		r.readErr = errors.New("temporary read failure")
		r.usage = codexUsage{}
		wait := r.admit(t, "b")
		if wait <= 0 || wait > 2*time.Minute || r.admit(t, "a") <= 0 || r.reads != 2 || r.takeSent() != "" {
			t.Fatalf("after read failure, restart %t: wait %v, reads %d", reset, wait, r.reads)
		}
		if reset {
			r.now = until
			if r.admit(t, "a") != 0 || r.reads != 3 {
				t.Fatal("still held after the expected reset with no new reading")
			}
		} else {
			r.now = r.now.Add(wait)
			r.readErr = nil
			r.fine(90)
			if r.admit(t, "a") != 0 || r.reads != 3 || r.takeSent() != "coord back" {
				t.Fatal("missed the early reset after a failed read")
			}
		}
	}
}

func TestUsageCreditsOnlyWhenAllowed(t *testing.T) {
	r, _ := newUsageRig(t)
	r.out(r.now.Add(time.Hour))
	r.usage.credits = true
	if wait := r.admit(t, "a"); wait == 0 {
		t.Fatal("credits spent without the setting")
	}
	r2, _ := newUsageRig(t)
	r2.config.CodexSpendCredits = true
	r2.out(r2.now.Add(time.Hour))
	r2.usage.credits = true
	if wait := r2.admit(t, "a"); wait != 0 {
		t.Fatalf("held with credits allowed: %v", wait)
	}
}

func TestUsageWarnsOnceAWeekWhenLow(t *testing.T) {
	r, restart := newUsageRig(t)
	r.fine(40)
	r.admit(t, "a")
	if got := r.takeSent(); got != "" {
		t.Fatalf("warned at 40%%: %q", got)
	}
	r.fine(15)
	r.now = r.now.Add(time.Minute)
	if wait := r.admit(t, "a"); wait != 0 {
		t.Fatalf("held while low: %v", wait)
	}
	if got := r.takeSent(); got != "coord low, codex-coord low" {
		t.Fatalf("low warning told %q", got)
	}
	restart()
	r.now = r.now.Add(time.Minute)
	r.usage.weeklyLeft = 10
	r.usage.weeklyResets = r.usage.weeklyResets.Add(-time.Second)
	r.admit(t, "a")
	if got := r.takeSent(); got != "" {
		t.Fatalf("warned twice: %q", got)
	}
	r.fine(12) // a new week
	r.now = r.now.Add(time.Minute)
	r.admit(t, "a")
	if got := r.takeSent(); got != "coord low, codex-coord low" {
		t.Fatalf("new week told %q", got)
	}
}

func TestCodexWakeHeldWhileOutOfUsage(t *testing.T) {
	r, _ := newUsageRig(t)
	r.out(r.now.Add(time.Hour))
	target := "chat"
	var woke []string
	n := hostNotifier(t, nil, &fakeReporter{}, &target, func(chat, _ string) error { woke = append(woke, chat); return nil })
	n.usage = r.gate
	n.signal(1, 0)
	if wait := n.fire(t.Context()); wait <= 0 || len(woke) != 0 || !n.outstanding() {
		t.Fatalf("held wake: wait %v woke %q outstanding %v", wait, woke, n.outstanding())
	}
	r.now = r.now.Add(time.Hour + time.Minute)
	r.fine(100)
	if n.fire(t.Context()); len(woke) != 1 || n.outstanding() {
		t.Fatalf("after reset: woke %q outstanding %v", woke, n.outstanding())
	}
}

func TestWakeTurnOutOfUsageIsNotDelivered(t *testing.T) {
	r, _ := newUsageRig(t)
	r.fine(100)
	var mu sync.Mutex
	turn := codexTurn{Status: "inProgress"}
	r.gate.every = time.Millisecond
	r.gate.turn = func(context.Context, string, int64) (codexTurn, error) {
		mu.Lock()
		defer mu.Unlock()
		return turn, nil
	}
	r.gate.queued = func(context.Context, string) (bool, error) { return false, nil }
	target := "chat"
	n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error { return nil })
	n.usage = r.gate
	n.signal(2, 0)
	n.fire(t.Context())
	if n.outstanding() {
		t.Fatal("wake not sent")
	}
	time.Sleep(20 * time.Millisecond)
	if n.outstanding() {
		t.Fatal("a running turn counted as failed")
	}
	done := time.Now().Unix() + 1
	mu.Lock()
	turn = codexTurn{Status: "failed", CompletedAt: &done}
	_ = json.Unmarshal([]byte(`{"codexErrorInfo":"usageLimitExceeded"}`), &turn.Error)
	mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for !n.outstanding() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !n.outstanding() {
		t.Fatal("wake whose turn ran out of usage counted as delivered")
	}
	r.gate.mu.Lock()
	held := !r.gate.state.HeldSince.IsZero() && slices.ContainsFunc(r.gate.state.Waiting, func(w usageWaiter) bool { return w.Chat == "chat" })
	r.gate.mu.Unlock()
	if !held {
		t.Fatal("Codex wakes not held after the failed turn")
	}
	// The retried wake is held, not sent into the same failure.
	if wait := n.fire(t.Context()); wait <= 0 || !n.outstanding() {
		t.Fatalf("retry after failed turn: wait %v", wait)
	}
}

func TestWakeTurnJobSurvivesUsageHoldRestart(t *testing.T) {
	r, restart := newUsageRig(t)
	r.gate.every = time.Millisecond
	r.gate.turn = func(context.Context, string, int64) (codexTurn, error) {
		done := time.Now().Unix() + 1
		turn := codexTurn{Status: "failed", CompletedAt: &done}
		_ = json.Unmarshal([]byte(`{"codexErrorInfo":"usageLimitExceeded"}`), &turn.Error)
		return turn, nil
	}
	worker := &Worker{key: "test/job-only"}
	n := newNotifier(r.config, worker, r.gate.store)
	n.usage = r.gate
	n.watchTurn(t.Context(), "chat", wakeBatch{jobs: 1})
	deadline := time.Now().Add(5 * time.Second)
	for !n.outstanding() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !n.outstanding() {
		t.Fatal("failed turn was never requeued")
	}
	restart()
	n = newNotifier(r.config, worker, r.gate.store)
	if got := n.take(); got.jobs != 1 {
		t.Fatalf("job wake lost on restart: %+v", got)
	} else {
		n.finish(got, false)
	}
	restart()
	if newNotifier(r.config, worker, r.gate.store).outstanding() {
		t.Fatal("completed job wake replayed twice")
	}
}

func TestWakeTurnThatCompletesIsDelivered(t *testing.T) {
	r, _ := newUsageRig(t)
	r.fine(100)
	done := time.Now().Unix() + 1
	calls := 0
	checked := make(chan struct{}, 1)
	var mu sync.Mutex
	r.gate.every = time.Millisecond
	r.gate.turn = func(context.Context, string, int64) (codexTurn, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		select {
		case checked <- struct{}{}:
		default:
		}
		return codexTurn{Status: "completed", CompletedAt: &done}, nil
	}
	r.gate.queued = func(context.Context, string) (bool, error) { return false, nil }
	target := "chat"
	n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error { return nil })
	n.usage = r.gate
	n.signal(1, 0)
	n.fire(t.Context())
	select {
	case <-checked:
	case <-time.After(3 * time.Second):
		t.Fatal("turn was never checked")
	}
	mu.Lock()
	defer mu.Unlock()
	if n.outstanding() || calls != 1 {
		t.Fatalf("completed turn: outstanding %v, checked %d times", n.outstanding(), calls)
	}
}

func TestRetryTurnKeepsNewerCursorAndRechecksInbox(t *testing.T) {
	target := "chat"
	store := openCursorStore(filepath.Join(t.TempDir(), "cursors.json"))
	n := hostNotifier(t, store, &fakeReporter{}, &target, func(string, string) error { return nil })
	n.observe(wakeBatch{messages: 1, cursor: "A"})
	sent := n.take()
	n.finish(sent, false)
	n.observe(wakeBatch{cursor: "B"})
	n.retryTurn(sent)
	retry := n.take()
	if msg, _, err := n.prepareWake(t.Context(), retry); err != nil || msg == "" {
		t.Fatalf("retry must check pending messages even before a reminder is due: %q %v", msg, err)
	}
	n.finish(retry, false)
	if got := store.get(n.worker.key); got != "B" {
		t.Fatalf("retry moved cursor back to %q", got)
	}
}

func TestRetryTurnCannotAcknowledgeANewerHostMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	store := openCursorStore(path)
	ledger, err := openHostWakeLedger(store, "host")
	if err != nil {
		t.Fatal(err)
	}
	job := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat-one", ClaimGeneration: 1, Sequence: 2, EventType: "job.ready", JobID: "job-one"}
	delta, err := ledger.accept("c2", []client.HostWakeAttentionItem{job}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	sent := delta["one"]
	target := "chat-one"
	n := hostNotifier(t, store, &fakeReporter{}, &target, func(string, string) error { return nil })
	n.hostRetryJobs = func(b wakeBatch) error { return ledger.retryJobs(sent.Claim, b) }
	n.hostDone = func(b wakeBatch) {
		if err := ledger.acknowledge(sent.Claim, b); err != nil {
			t.Fatal(err)
		}
	}
	n.observe(sent.batch())
	b := n.take()
	n.finish(b, false)
	n.retryTurn(b)
	retry := n.take()
	message := job
	message.Sequence, message.EventType, message.JobID = 3, "message.sent", ""
	if _, err = ledger.accept("c3", []client.HostWakeAttentionItem{message}, nil, ""); err != nil {
		t.Fatal(err)
	}
	n.finish(retry, false)
	resumed, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	if got := resumed.snapshot().Claims["one"]; got.Messages != 1 || len(got.Jobs) != 0 {
		t.Fatalf("retry affected new message or missed its own job: %+v", got)
	}
}

func TestTransientNoticeFailuresRetryOnlyMissingRecipients(t *testing.T) {
	r, restart := newUsageRig(t)
	r.fine(12)
	original := r.gate.send
	r.gate.send = func(ctx context.Context, c *Config, l client.WakeLocation, text string) error {
		if l.Target == "coord" {
			return errors.New("offline")
		}
		return original(ctx, c, l, text)
	}
	r.admit(t, "a")
	if got := r.takeSent(); got != "codex-coord low" {
		t.Fatal(got)
	}
	restart()
	r.admit(t, "a")
	if got := r.takeSent(); got != "coord low" {
		t.Fatal(got)
	}
	r.out(r.now.Add(time.Hour))
	r.now = r.now.Add(2 * time.Minute)
	r.admit(t, "a")
	if got := r.takeSent(); got != "coord out" {
		t.Fatal(got)
	}
	r.fine(90)
	r.now = r.now.Add(time.Hour)
	r.gate.send = func(context.Context, *Config, client.WakeLocation, string) error { return errors.New("offline") }
	if wait := r.admit(t, "a"); wait > 0 {
		t.Fatal("failed recovery held a wake")
	}
	restart()
	r.admit(t, "a")
	r.admit(t, "a")
	if got := r.takeSent(); got != "coord back" {
		t.Fatal(got)
	}
}

func TestOverlappingTurnWatchesKeepBothJobsAndIgnoreLateResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newUsageRig(t)
		g := r.gate
		g.every = time.Millisecond
		target := "chat"
		n := hostNotifier(t, nil, &fakeReporter{}, &target, nil)
		n.usage = g
		n.lastWake = time.Now()
		restored := make(chan wakeBatch, 2)
		n.hostRetryJobs = func(batch wakeBatch) error { restored <- batch; return nil }
		var mu sync.Mutex
		attempts := 0
		g.queued = func(context.Context, string) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			if attempts == 1 {
				return false, errors.New("temporary")
			}
			return attempts == 2, nil
		}
		first, release := make(chan struct{}), make(chan struct{})
		calls := 0
		g.turn = func(ctx context.Context, _ string, _ int64) (codexTurn, error) {
			mu.Lock()
			calls++
			call, probes := calls, attempts
			mu.Unlock()
			if probes < 3 {
				t.Error("turn read before queue cleared")
			}
			if call == 1 {
				close(first)
				<-release
				if ctx.Err() == nil {
					t.Error("replacement did not cancel first watch")
				}
				// Simulate an RPC returning its actual failure despite cancellation.
			}
			done := time.Now().Unix() + 1
			turn := codexTurn{Status: "failed", CompletedAt: &done}
			_ = json.Unmarshal([]byte(`{"codexErrorInfo":"usageLimitExceeded"}`), &turn.Error)
			return turn, nil
		}
		n.watchTurn(t.Context(), target, wakeBatch{jobs: 1, hostSequence: 1, hostJobs: map[string]int64{"one": 1}})
		select {
		case <-first:
		case <-time.After(3 * time.Second):
			t.Fatal("no first probe")
		}
		n.watchTurn(t.Context(), target, wakeBatch{jobs: 1, hostSequence: 2, hostJobs: map[string]int64{"two": 2}})
		close(release)
		select {
		case b := <-restored:
			if b.jobs != 2 || b.hostJobs["one"] != 1 || b.hostJobs["two"] != 2 {
				t.Fatal(b)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("jobs lost")
		}
		synctest.Wait()
		if len(restored) != 0 {
			t.Fatal("obsolete probe restored jobs again")
		}
	})
}

func TestResetBeforeFirstPollKeepsUsageFailure(t *testing.T) {
	before, after := int64(100), int64(102)
	failed := codexTurn{Status: "failed", CompletedAt: &before}
	if err := json.Unmarshal([]byte(`{"codexErrorInfo":"usageLimitExceeded"}`), &failed.Error); err != nil {
		t.Fatal(err)
	}
	turns := []codexTurn{{Status: "completed", CompletedAt: &after}, failed}
	if got, err := selectWakeTurn(turns, 100); err != nil || !got.outOfUsage() {
		t.Fatalf("lost wake failure: %+v %v", got, err)
	}
	if got, err := selectWakeTurn(turns, 101); err != nil || got.Status != "completed" {
		t.Fatalf("included old failure: %+v %v", got, err)
	}
}

func TestJobHintsSurviveRestartBeforeFirstTurnPoll(t *testing.T) {
	for _, mode := range []string{"direct", "host", "timeout", "usage failure"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, _ := newUsageRig(t)
				r.fine(100)
				store := r.gate.store
				target := "chat"
				calls := 0
				n := hostNotifier(t, store, &fakeReporter{}, &target, func(string, string) error { calls++; return nil })
				n.usage = r.gate
				n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) { return client.WakeInboxDigest{}, nil }
				n.usage.turn = func(context.Context, string, int64) (codexTurn, error) {
					if mode == "timeout" {
						return codexTurn{Status: "inProgress"}, nil
					}
					done := time.Now().Unix()
					turn := codexTurn{Status: "completed", CompletedAt: &done}
					if mode == "usage failure" {
						turn.Status = "failed"
						_ = json.Unmarshal([]byte(`{"codexErrorInfo":"usageLimitExceeded"}`), &turn.Error)
					}
					return turn, nil
				}
				count := func() int { return newNotifier(n.config, n.worker, openCursorStore(store.path)).take().jobs }
				if mode == "host" {
					ledger, err := openHostWakeLedger(store, "host")
					if err != nil {
						t.Fatal(err)
					}
					item := client.HostWakeAttentionItem{WorkerID: "worker", Kind: "codex", Target: target, ClaimGeneration: 1, Sequence: 2, EventType: "job.ready", JobID: "job-one"}
					delta, err := ledger.accept("c2", []client.HostWakeAttentionItem{item}, nil, "")
					if err != nil {
						t.Fatal(err)
					}
					work := delta[item.WorkerID]
					n.hostDone = func(b wakeBatch) {
						if err := ledger.acknowledge(work.Claim, b); err != nil {
							t.Error(err)
						}
					}
					n.hostReady = func(context.Context, []string) (bool, error) { return true, nil }
					n.observe(work.batch())
					count = func() int {
						l, err := openHostWakeLedger(openCursorStore(store.path), "host")
						if err != nil {
							t.Fatal(err)
						}
						if got := l.snapshot().Claims[item.WorkerID].Jobs["job-one"]; got == 2 {
							return 1
						} else if got != 0 {
							t.Fatal(got)
						}
						return 0
					}
				} else {
					n.observe(wakeBatch{cursor: "c2", jobs: 1})
				}
				n.fire(t.Context())
				if calls != 1 || n.outstanding() {
					t.Fatal("wake was not accepted")
				}
				if count() != 1 {
					t.Error("lost accepted job before first turn check")
				}
				if mode == "direct" {
					n.observe(wakeBatch{cursor: "c3", jobs: 1})
					n.fire(t.Context())
					if calls != 2 || count() != 2 {
						t.Error("lost an overlapping job")
					}
				}
				time.Sleep(turnWatchEvery + time.Second)
				synctest.Wait()
				if mode == "usage failure" {
					if count() != 1 || !n.outstanding() {
						t.Fatal("lost failed turn")
					}
					return
				}
				if mode == "timeout" {
					if count() != 1 {
						t.Error("forgot running turn")
					}
					time.Sleep(turnWatchFor)
					synctest.Wait()
				}
				if count() != 0 {
					t.Fatal("replayed settled wake")
				}
			})
		})
	}
}

func TestTurnCheckpointFailureRetainsJobAndCursor(t *testing.T) {
	r, _ := newUsageRig(t)
	r.fine(100)
	store := r.gate.store
	target := "chat"
	n := hostNotifier(t, store, &fakeReporter{}, &target, func(string, string) error { return nil })
	n.usage = r.gate
	n.observe(wakeBatch{cursor: "prior"})
	n.observe(wakeBatch{cursor: "next", jobs: 1})
	store.loadErr = errors.New("unwritable checkpoint")
	if n.fire(t.Context()) <= 0 || !n.outstanding() || store.get(n.worker.key) != "prior" || n.turnWatch != 0 {
		t.Fatal("checkpoint failure released the job or advanced the cursor")
	}
}

func TestStoppedNotifierLeavesUnsettledJobsForRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newUsageRig(t)
		target := "chat"
		n := hostNotifier(t, r.gate.store, &fakeReporter{}, &target, nil)
		n.usage = r.gate
		n.config.StuckMinutes = 5
		entered, release := make(chan struct{}), make(chan struct{})
		n.usage.turn = func(ctx context.Context, _ string, _ int64) (codexTurn, error) {
			close(entered)
			<-release
			if ctx.Err() == nil {
				t.Error("probe not canceled")
			}
			done := time.Now().Unix()
			return codexTurn{Status: "completed", CompletedAt: &done}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		n.watchCodex(target)
		timer := n.stuckTimer
		if err := n.watchTurn(ctx, target, wakeBatch{jobs: 1}); err != nil {
			t.Fatal(err)
		}
		go n.run(ctx)
		<-entered
		cancel()
		synctest.Wait()
		close(release)
		synctest.Wait()
		if n.stuckTimer != nil || timer.Stop() {
			t.Error("stuck timer not stopped")
		}
		if got := newNotifier(n.config, n.worker, openCursorStore(n.state.path)).take(); got.jobs != 1 {
			t.Fatal("late result erased restart job")
		}
	})
}

func TestDequeuedWakeWaitsForItsOwnTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newUsageRig(t)
		target := "chat"
		n := hostNotifier(t, r.gate.store, &fakeReporter{}, &target, nil)
		n.usage = r.gate
		n.lastWake = time.Now()
		n.queuedAt = n.lastWake
		n.usage.every = time.Second
		n.usage.queued = func(context.Context, string) (bool, error) { return false, nil }
		calls := 0
		n.usage.turn = func(context.Context, string, int64) (codexTurn, error) {
			calls++
			done := time.Now().Unix()
			turn := codexTurn{Status: "completed", CompletedAt: &done}
			switch calls {
			case 1:
				started := n.queuedAt.Unix() - 1
				turn.StartedAt = &started
			case 2: // Missing start time cannot identify the queued turn.
			case 3: // A previous turn may have started in the same second.
				started := n.queuedAt.Unix()
				turn.StartedAt = &started
			default:
				started := n.queuedAt.Unix() + 1
				turn.StartedAt = &started
			}
			return turn, nil
		}
		if err := n.watchTurn(t.Context(), target, wakeBatch{jobs: 1}); err != nil {
			t.Fatal(err)
		}
		for i, want := range []int{1, 1, 1, 0} {
			time.Sleep(time.Second)
			synctest.Wait()
			if got := newNotifier(n.config, n.worker, openCursorStore(n.state.path)).take().jobs; got != want {
				t.Fatalf("poll %d: got %d saved jobs, want %d", i+1, got, want)
			}
		}
	})
}

func TestTurnSettlementPreservesOverlappingRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newUsageRig(t)
		n := newNotifier(r.config, &Worker{key: "overlap"}, r.gate.store)
		n.usage = r.gate
		defer n.stopWatches()
		saved := func(want int) {
			t.Helper()
			if got := newNotifier(n.config, n.worker, openCursorStore(n.state.path)).take().jobs; got != want {
				t.Fatalf("saved jobs %d, want %d", got, want)
			}
		}
		n.signal(0, 1)
		newer := n.take()
		// A failure on the previous turn arrives during the next send.
		n.retryTurn(wakeBatch{jobs: 2})
		if err := n.watchTurn(t.Context(), "chat", newer); err != nil {
			t.Fatal(err)
		}
		n.finish(wakeBatch{}, false)
		saved(3)
		retry := n.take()
		n.turnMu.Lock()
		n.settleTurnJobs()
		n.turnMu.Unlock()
		saved(2)
		if retry.jobs != 2 {
			t.Fatal(retry)
		}
		if err := n.watchTurn(t.Context(), "chat", retry); err != nil {
			t.Fatal(err)
		}
		saved(2)
		n.finish(wakeBatch{}, false)
		n.turnMu.Lock()
		n.settleTurnJobs()
		n.turnMu.Unlock()
		saved(0)
	})
}

func TestConfirmedLimitWithoutResetSurvivesFailedRead(t *testing.T) {
	for _, reboot := range []bool{false, true} {
		r, restart := newUsageRig(t)
		r.fine(60)
		if r.admit(t, "a") != 0 {
			t.Fatal("healthy wake held")
		}
		r.gate.limitHit("a")
		r.now = r.now.Add(usageHeldRecheck)
		if reboot {
			restart()
		}
		r.readErr = errors.New("temporarily unavailable")
		wait := r.admit(t, "a")
		if wait <= 0 || wait > time.Minute || r.admit(t, "b") <= 0 {
			t.Fatalf("restart %t lost hold: %s", reboot, wait)
		}
		r.now = r.now.Add(wait)
		r.readErr = nil
		if r.admit(t, "a") != 0 {
			t.Fatal("healthy reading did not release the wake")
		}
	}
}

func TestUsageRecoveryRechecksOriginalChat(t *testing.T) {
	for _, mode := range []string{"paused", "moved", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			r, restart := newUsageRig(t)
			r.out(r.now.Add(2 * time.Minute))
			r.admit(t, "a")
			if got := r.takeSent(); got != "coord out" {
				t.Fatal(got)
			}
			r.now = r.now.Add(2 * time.Minute)
			r.fine(90)
			r.gate.lookup = func(context.Context) ([]outageChat, error) {
				switch mode {
				case "paused":
					return nil, nil
				case "moved":
					return []outageChat{{Kind: "claude", Host: "pc", Target: "elsewhere"}}, nil
				default:
					return nil, errors.New("temporarily unavailable")
				}
			}
			r.admit(t, "a")
			if got := r.takeSent(); got != "" {
				t.Fatalf("recovery sent without current recipient: %s", got)
			}
			restart()
			r.admit(t, "a")
			r.admit(t, "a")
			want := ""
			if mode == "unavailable" {
				want = "coord back"
			}
			if got := r.takeSent(); got != want {
				t.Fatalf("after restart got %q, want %q", got, want)
			}
		})
	}
}

func TestTurnExpiryKeepsUnconfirmedJobs(t *testing.T) {
	for _, mode := range []string{"direct", "host"} {
		t.Run(mode, func(t *testing.T) {
			host := mode == "host"
			synctest.Test(t, func(t *testing.T) {
				r, _ := newUsageRig(t)
				n := newNotifier(r.config, &Worker{key: "unknown"}, r.gate.store)
				n.usage, n.lastWake = r.gate, time.Now()
				defer n.stopWatches()
				r.gate.every = time.Minute
				r.gate.queued = func(context.Context, string) (bool, error) {
					return false, errors.New("queue unavailable")
				}
				b := wakeBatch{jobs: 1}
				var acknowledged, restored bool
				if host {
					b.hostSequence, b.hostJobs = 9, map[string]int64{"one": 9}
					n.hostDone = func(wakeBatch) { acknowledged = true }
					n.hostRetryJobs = func(batch wakeBatch) error {
						restored = batch.hostJobs["one"] == 9
						return nil
					}
				}
				if err := n.watchTurn(t.Context(), "chat", b); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				time.Sleep(turnWatchFor)
				synctest.Wait()
				retry := n.take()
				if retry.jobs != 1 || acknowledged || r.gate.forced {
					t.Fatalf("jobs=%d acknowledged=%v forced=%v", retry.jobs, acknowledged, r.gate.forced)
				}
				if host {
					if !restored || retry.hostJobs["one"] != 9 {
						t.Fatal("lost original host job")
					}
				} else if retry.retryJobs != 1 || newNotifier(n.config, n.worker, openCursorStore(n.state.path)).take().jobs != 1 {
					t.Fatal("lost direct reminder on restart")
				}
			})
		})
	}
}
