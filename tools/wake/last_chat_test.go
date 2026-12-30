package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type fakeReporter struct {
	down    bool
	health  []string
	missing []string
}

func (f *fakeReporter) ReportHealthIssue(_ context.Context, _, worker, kind, state, _, _ string) (client.HealthReport, error) {
	if f.down {
		return client.HealthReport{}, errors.New("service unavailable")
	}
	f.health = append(f.health, worker+" "+kind+" "+state)
	return client.HealthReport{Outcome: state}, nil
}

func (f *fakeReporter) ReportMissingWakeChat(ctx context.Context, _, worker string, claim client.WakeLocationClaim, last string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.missing = append(f.missing, fmt.Sprintf("%s %s last=%s", worker, claim.Target, last))
	return nil
}

// hostNotifier is a worker followed through a manager login, whose chats are
// the given ones.
func hostNotifier(t *testing.T, state *cursorStore, reporter *fakeReporter, target *string, send func(target, text string) error) *notifier {
	t.Helper()
	old := openProblems
	openProblems = newProblems()
	t.Cleanup(func() { openProblems = old })
	w := &Worker{Name: "worker_luna", key: "i/p/worker_luna", id: "worker_luna", manager: reporter}
	n := newNotifier(&Config{Host: "host"}, w, state)
	n.hostLookup = func(context.Context) (client.WakeLocation, error) {
		return client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Host: "host", Target: *target}}, nil
	}
	n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) { return client.WakeInboxDigest{Pending: 1}, nil }
	n.send = func(_ context.Context, _ *Config, l client.WakeLocation, text string) error {
		return send(l.Target, text)
	}
	return n
}

func TestMissingClaimedChatFallsBackToLastWorkingChat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursors.json")
	reporter, target := &fakeReporter{}, "typo"
	var woke []string
	send := func(chat, text string) error {
		if chat != "real" {
			return fmt.Errorf("codex queue: %w", errNoChat)
		}
		woke = append(woke, text)
		return nil
	}
	n := hostNotifier(t, openCursorStore(path), reporter, &target, send)

	// A first claim that was never right has nowhere to fall back to.
	n.signal(1, 0)
	n.fire(t.Context())
	if !n.outstanding() || !slices.Equal(reporter.missing, []string{"worker_luna typo last="}) {
		t.Fatalf("first bad claim: outstanding=%v reports=%q", n.outstanding(), reporter.missing)
	}
	target = "real"
	n.fire(t.Context())
	if n.outstanding() || len(woke) != 1 || strings.Contains(woke[0], "wake address is wrong") {
		t.Fatalf("correct claim: woke=%q", woke)
	}

	// A later typo, after a helper restart, still reaches the last working chat.
	target = "typo-again"
	n = hostNotifier(t, openCursorStore(path), reporter, &target, send)
	for range 2 {
		n.signal(1, 0)
		n.fire(t.Context())
	}
	if n.outstanding() || len(woke) != 3 || !strings.Contains(woke[1], "typo-again does not exist on host") || !strings.Contains(woke[1], "target real.") {
		t.Fatalf("fallback: woke=%q", woke)
	}
	if want := []string{"worker_luna typo last=", "worker_luna typo-again last=real"}; !slices.Equal(reporter.missing, want) {
		t.Fatalf("coordinator reports = %q, want %q", reporter.missing, want)
	}
}

func TestFailingWakesRaiseOneProblemUntilOneGetsThrough(t *testing.T) {
	reporter, target := &fakeReporter{}, "chat"
	result := errPermanent
	n := hostNotifier(t, nil, reporter, &target, func(string, string) error { return result })
	now := time.Now()
	n.now = func() time.Time { return now }
	fail := func(err error, after time.Duration) {
		now = now.Add(after)
		result = err
		n.signal(1, 0)
		n.fire(t.Context())
	}
	// errNoChat stands in for any failure the helper keeps retrying.
	fail(errNoChat, 0)
	fail(errNoChat, wakeFailureAlert-time.Second)
	if len(reporter.health) != 0 {
		t.Fatalf("reported while still retrying: %q", reporter.health)
	}
	reporter.down = true
	fail(errNoChat, time.Second)
	reporter.down = false
	fail(errNoChat, time.Minute)
	fail(errNoChat, time.Hour)
	fail(nil, time.Minute)
	fail(errNoChat, time.Minute)
	fail(errBusy, time.Minute)
	fail(errNoChat, wakeFailureAlert)
	if want := []string{"worker_luna wake_failed open", "worker_luna wake_failed resolved"}; !slices.Equal(reporter.health, want) {
		t.Fatalf("health reports = %q, want %q", reporter.health, want)
	}
	// Nothing retries a permanent failure, so it is reported at once.
	fail(errPermanent, 0)
	if len(reporter.health) != 3 {
		t.Fatalf("permanent failure not reported: %q", reporter.health)
	}
}

func TestDeliverTellsAMissingChatFromAStoppedOne(t *testing.T) {
	bin, claude := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	script := "#!/bin/sh\ncase \"$3\" in gone) echo 'Error: failed to read thread: no rollout found for thread id gone (code -32603)' >&2;; *) echo 'Error: locked' >&2;; esac\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(claude, "projects", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claude, "projects", "p", "stopped.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind, target string
		missing      bool
	}{{"codex", "gone", true}, {"codex", "locked", false}, {"claude", "gone", true}, {"claude", "stopped", false}} {
		err := deliver(t.Context(), &Config{Host: "host"}, client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: tc.kind, Host: "host", Target: tc.target}}, "wake")
		if err == nil || errors.Is(err, errNoChat) != tc.missing {
			t.Errorf("%s %s: err=%v, want missing=%v", tc.kind, tc.target, err, tc.missing)
		}
	}
}

func TestMissingChatReclaimedAfterClear(t *testing.T) {
	reporter, target := &fakeReporter{}, "missing"
	n := hostNotifier(t, nil, reporter, &target, nil)
	claim := client.WakeLocation{Revision: 1, ClaimedAt: "2026-12-24T08:00:00Z", WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Host: "host", Target: target}}
	n.reportMissingChat(t.Context(), claim, "")
	n.reportMissingChat(t.Context(), claim, "")
	claim.ClaimedAt = "2026-12-24T09:00:00Z"
	n.reportMissingChat(t.Context(), claim, "")
	if len(reporter.missing) != 2 {
		t.Fatalf("expected one notice for each claim, got %v", reporter.missing)
	}
}

func TestMissingChatHonorsSenderCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reporter, target := &fakeReporter{}, "missing"
	n := hostNotifier(t, openCursorStore(filepath.Join(t.TempDir(), "state")), reporter, &target, func(chat, text string) error {
		if chat != target {
			t.Fatal("sent fallback after cancellation")
		}
		cancel()
		return errNoChat
	})
	location, _ := n.hostLookup(ctx)
	last := location
	last.Target = "previous"
	n.saveLastChat(last)
	_, err := n.sendWake(ctx, location, "wake")
	if !errors.Is(err, context.Canceled) || len(reporter.missing) != 0 {
		t.Fatal(err, reporter.missing)
	}
}
