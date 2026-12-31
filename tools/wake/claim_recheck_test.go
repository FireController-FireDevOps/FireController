package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestHostClaimLostDuringUsageCheckStopsWake(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		keep bool
	}{{"claim gone", errUnclaimed, false}, {"claim unreadable", errors.New("offline"), true}} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newUsageRig(t)
			r.fine(100)
			target := "chat"
			n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error {
				t.Error("sent without a current claim")
				return nil
			})
			n.usage = r.gate
			lookup := n.hostLookup
			n.hostLookup = func(ctx context.Context) (client.WakeLocation, error) {
				if r.reads > 0 {
					return client.WakeLocation{}, tc.err
				}
				return lookup(ctx)
			}
			n.signal(1, 0)
			if n.fire(t.Context()) <= 0 || n.outstanding() != tc.keep {
				t.Fatalf("outstanding = %v, want %v", n.outstanding(), tc.keep)
			}
		})
	}
}

// A direct worker's claim or pause can change during the wait before a retry.
func TestDirectRetryUsesCurrentClaim(t *testing.T) {
	id := "worker_" + strings.Repeat("c", 32)
	workerPath := "/api/v1/projects/project/workers/" + id
	var mu sync.Mutex
	location := client.WakeLocation{WorkerID: id, Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Host: "host", Target: "old"}}
	pause := client.WorkerPause{WorkerID: id}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var result any
		switch r.URL.Path {
		case "/api/v1/instance":
			result = map[string]string{"instance_id": "instance"}
		case workerPath + "/wake-location":
			result = location
		case workerPath + "/pause":
			result = pause
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("synthetic-wake-test-credential"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(t.Context(), profile.Binding{
		Context:        profile.Context{Profile: "test", ServerURL: server.URL, InstanceID: "instance", ProjectID: "project", WorkerID: id},
		CredentialFile: token,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	target := "unused"
	var sent []string
	n := hostNotifier(t, nil, &fakeReporter{}, &target, nil)
	n.hostLookup = nil
	n.worker.client.Store(c)
	n.send = func(_ context.Context, _ *Config, l client.WakeLocation, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, l.Target)
		location.Target, location.Revision = "new", 2
		return errBeforeMessage
	}
	n.signal(1, 0)
	if n.fire(t.Context()) <= 0 || !n.outstanding() || !slices.Equal(sent, []string{"old"}) {
		t.Fatalf("retry used the replaced claim: %q", sent)
	}
	current := location
	if err := n.confirmClaim(t.Context(), current); err != nil {
		t.Fatalf("current claim refused: %v", err)
	}
	mu.Lock()
	pause.Paused, pause.Revision = true, 1
	mu.Unlock()
	if err := n.confirmClaim(t.Context(), current); !errors.Is(err, errClaimChanged) {
		t.Fatalf("a pause during the wait was ignored: %v", err)
	}
	if n.fire(t.Context()) != 0 || n.outstanding() || len(sent) != 1 {
		t.Fatalf("paused wake was not dropped: %q", sent)
	}
}

func TestEmptyBacklogEndsFailurePeriod(t *testing.T) {
	routine := client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: "routine", Target: "trig_test"}}
	for _, kind := range []string{"routine", "stale host job"} {
		reporter, target := &fakeReporter{}, "chat"
		n := hostNotifier(t, nil, reporter, &target, func(string, string) error { return errors.New("offline") })
		now, pending, ready := time.Now(), 1, true
		n.now = func() time.Time { return now }
		n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) {
			return client.WakeInboxDigest{Pending: pending}, nil
		}
		wake := func() { n.signal(1, 0); n.fireRoutine(t.Context(), routine, 0) }
		if kind != "routine" {
			n.hostReady = func(context.Context, []string) (bool, error) { return ready, nil }
			wake = func() {
				n.observe(wakeBatch{jobs: 1, hostSequence: 1, hostJobs: map[string]int64{"job": 1}})
				synctest.Test(t, func(t *testing.T) { n.fire(t.Context()) })
			}
		}
		wake()
		pending, ready = 0, false
		wake()
		if n.outstanding() {
			t.Fatalf("%s: handled work still pending", kind)
		}
		now = now.Add(wakeFailureAlert + time.Minute)
		pending, ready = 1, true
		wake()
		if len(reporter.health) != 0 {
			t.Errorf("%s: idle time counted as failing: %q", kind, reporter.health)
		}
		now = now.Add(wakeFailureAlert)
		wake()
		if len(reporter.health) != 1 {
			t.Errorf("%s: a real failure period was not reported: %q", kind, reporter.health)
		}
	}
}

func TestRefusedReminderStaysDue(t *testing.T) {
	target, result := "chat", errPermanent
	n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error { return result })
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	n.now = func() time.Time { return now }
	oldest := now.Add(-2 * time.Hour)
	n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) {
		return client.WakeInboxDigest{Pending: 1, Oldest: &client.WakeDigestEntry{CreatedAt: oldest.Format(time.RFC3339Nano)}}, nil
	}
	remind := func() bool {
		now = now.Add(time.Minute)
		n.scheduleReminder(oldest, 0, 0)
		due := n.outstanding()
		n.fire(t.Context())
		return due
	}
	if !remind() || !remind() {
		t.Fatal("a refused reminder counted as given")
	}
	result = nil
	if !remind() || remind() {
		t.Fatal("a delivered reminder did not start the repeat interval")
	}
}

// The wake reached the last working chat, but the coordinator still has to hear.
func TestMissingChatReportRetriedWithoutAnotherWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reporter, target := &flakyMissingReporter{fails: 2}, "typo"
		var sent []string
		n := hostNotifier(t, openCursorStore(filepath.Join(t.TempDir(), "state")), &reporter.fakeReporter, &target, func(chat, _ string) error {
			sent = append(sent, chat)
			if chat == "typo" {
				return errNoChat
			}
			return nil
		})
		n.worker.manager = reporter
		n.state.set(lastChatKey(n.worker.key), "codex previous")
		n.signal(1, 0)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go n.run(ctx)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if !slices.Equal(sent, []string{"typo", "previous"}) || !slices.Equal(reporter.missing, []string{"worker_luna typo last=previous"}) {
			t.Fatalf("sent %q, reported %q", sent, reporter.missing)
		}
	})
}

// A report owed while the login is away waits for it to come back.
func TestMissingChatReportWaitsForConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reporter, target := &fakeReporter{}, "typo"
		n := hostNotifier(t, nil, reporter, &target, func(string, string) error { return nil })
		n.worker.manager = nil
		claim, _ := n.hostLookup(t.Context())
		n.reportMissingChat(t.Context(), claim, "previous")
		time.Sleep(time.Minute)
		<-n.missingRetry
		n.reportMissingChat(t.Context(), n.missingOwed, n.missingOwedLast)
		n.worker.manager = reporter
		time.Sleep(time.Minute)
		<-n.missingRetry
		n.reportMissingChat(t.Context(), n.missingOwed, n.missingOwedLast)
		if n.missingRetry != nil || len(reporter.missing) != 1 || !strings.HasSuffix(reporter.missing[0], "last=previous") {
			t.Fatalf("still owed=%v, reported %q", n.missingRetry != nil, reporter.missing)
		}
	})
}

// Two workers can share one stopped chat, and both may wake it at once.
func TestConcurrentClaudeStartsRestartOnce(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	calls := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\nsleep 0.2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { respawned.Delete("shared") })
	for round := range 2 { // first start, then one after an expired wait
		if round == 1 {
			respawned.Store("shared", time.Now().Add(-respawnWait))
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				<-start
				if err := respawnClaude(t.Context(), "shared"); err != nil {
					t.Error(err)
				}
			})
		}
		close(start)
		wg.Wait()
		data, _ := os.ReadFile(calls)
		if got := strings.Count(string(data), "respawn shared\n"); got != round+1 {
			t.Fatalf("restarts=%d, want %d", got, round+1)
		}
	}
}

type flakyMissingReporter struct {
	fakeReporter
	fails int
}

func (f *flakyMissingReporter) ReportMissingWakeChat(ctx context.Context, key, worker string, claim client.WakeLocationClaim, last string) error {
	if f.fails--; f.fails >= 0 {
		return errors.New("service unavailable")
	}
	return f.fakeReporter.ReportMissingWakeChat(ctx, key, worker, claim, last)
}

// claude respawn restarts a running session too, so a slow one must be left to start.
func TestSlowClaudeStartIsNotRestartedAndCountsAsFailing(t *testing.T) {
	bin, claude := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	calls := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\n[ ! -e "+bin+"/refuse ]\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { respawned.Delete("short") })
	count := func() int { data, _ := os.ReadFile(calls); return strings.Count(string(data), "respawn short\n") }
	for range 2 {
		if err := respawnClaude(t.Context(), "short"); err != nil || count() != 1 {
			t.Fatalf("err=%v restarts=%d, want one while it starts", err, count())
		}
	}
	respawned.Store("short", time.Now().Add(-respawnWait))
	if err := respawnClaude(t.Context(), "short"); err != nil || count() != 2 {
		t.Fatalf("err=%v restarts=%d, want another after the wait", err, count())
	}
	// A refused restart started nothing, so the next attempt may ask again.
	if err := os.WriteFile(filepath.Join(bin, "refuse"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	respawned.Delete("short")
	for want := 3; want <= 4; want++ {
		if err := respawnClaude(t.Context(), "short"); err == nil || count() != want {
			t.Fatalf("err=%v restarts=%d, want %d", err, count(), want)
		}
	}

	reporter, target, now := &fakeReporter{}, "chat", time.Now()
	attempts := 0
	n := hostNotifier(t, nil, reporter, &target, func(string, string) error { attempts++; return errNotStarted })
	n.now = func() time.Time { return now }
	n.signal(1, 0)
	n.fire(t.Context())
	now = now.Add(wakeFailureAlert)
	n.fire(t.Context())
	if attempts != 2 || !n.outstanding() || !slices.Equal(reporter.health, []string{"worker_luna wake_failed open"}) {
		t.Fatalf("attempts=%d outstanding=%v health=%q", attempts, n.outstanding(), reporter.health)
	}
}
