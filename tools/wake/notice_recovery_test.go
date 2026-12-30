package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestExhaustedReadingReplacesExpiredReset(t *testing.T) {
	for _, reboot := range []bool{false, true} {
		r, restart := newUsageRig(t)
		r.out(r.now.Add(time.Minute))
		r.admit(t, "first")
		r.now = r.now.Add(time.Minute)
		r.out(time.Time{})
		if r.admit(t, "first") <= 0 {
			t.Fatal("exhausted reading allowed a wake")
		}
		r.now = r.now.Add(usageHeldRecheck)
		if reboot {
			restart()
		}
		r.readErr = errors.New("read unavailable")
		if r.admit(t, "first") <= 0 {
			t.Errorf("restart %t lost the hold", reboot)
		}
		r.now = r.now.Add(usageFresh)
		r.readErr = nil
		r.fine(90)
		if r.admit(t, "first") != 0 {
			t.Fatal("fresh recovery did not release wake")
		}
	}
}

func TestRecoverySurvivesAnotherHold(t *testing.T) {
	for _, turn := range []bool{false, true} {
		r, restart := newUsageRig(t)
		r.out(time.Time{})
		r.admit(t, "first")
		if got := r.takeSent(); got != "coord out" {
			t.Fatal(got)
		}
		r.gate.send = func(context.Context, *Config, client.WakeLocation, string) error { return errors.New("offline") }
		r.now = r.now.Add(time.Hour)
		r.fine(90)
		r.admit(t, "first")
		r.now = r.now.Add(time.Hour)
		if turn {
			r.gate.limitHit("first")
		} else {
			r.out(time.Time{})
			r.admit(t, "first")
		}
		restart()
		r.fine(90)
		r.admit(t, "first")
		restart()
		r.admit(t, "first")
		if got := r.takeSent(); got != "coord back" {
			t.Errorf("turn %t: owed recovery after restart = %q", turn, got)
		}
	}
}

func TestRecoveryKeepsRecipientOnUnreadableProfile(t *testing.T) {
	r, restart := newUsageRig(t)
	r.out(time.Time{})
	r.admit(t, "first")
	if got := r.takeSent(); got != "coord out" {
		t.Fatal(got)
	}
	c := &Config{hostWakeSources: []profileRef{{file: filepath.Join(t.TempDir(), "missing"), name: "test"}}}
	r.gate.lookup = func(ctx context.Context) ([]outageChat, error) { return allCoordinatorChats(ctx, c) }
	r.fine(90)
	r.now = r.now.Add(time.Hour)
	r.admit(t, "first")
	if got := r.takeSent(); got != "" {
		t.Fatal(got)
	}
	restart()
	r.admit(t, "first")
	if got := r.takeSent(); got != "coord back" {
		t.Fatalf("owed recovery = %q", got)
	}
}

func TestUsageNoticeQuietBoundary(t *testing.T) {
	r, restart := newUsageRig(t)
	r.config.QuietHours = &QuietHours{Start: "03:01", End: "04:00"}
	r.out(time.Time{})
	lookup := r.gate.lookup
	r.gate.lookup = func(ctx context.Context) ([]outageChat, error) { r.now = r.now.Add(time.Minute); return lookup(ctx) }
	r.admit(t, "first")
	if got := r.takeSent(); got != "" {
		t.Fatalf("notice after quiet hours started: %s", got)
	}
	restart()
	r.now = r.now.Add(time.Hour)
	r.admit(t, "first")
	if got := r.takeSent(); got != "coord out" {
		t.Fatal(got)
	}
}

func TestReminderRetriesCheckpointWithoutSending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state")
		state := openCursorStore(path)
		n := newNotifier(&Config{}, &Worker{key: "fixture"}, state)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		n.recordReminder()
		if !n.lastReminder.Equal(at) {
			t.Fatal("lost reminder time")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go n.run(ctx)
		time.Sleep(inboxReminderCheck + time.Second)
		synctest.Wait()
		if got := openCursorStore(path).get(inboxReminderKey("fixture")); got != at.Format(time.RFC3339Nano) {
			t.Fatalf("saved reminder %q", got)
		}
		if n.outstanding() {
			t.Fatal("checkpoint retry queued another wake")
		}
	})
}

func TestLaunchOutputDelayIsUnconfirmed(t *testing.T) {
	if got := launchStarted(fmt.Errorf("output: %w", exec.ErrWaitDelay)); got != nil {
		t.Fatalf("drain timeout reported started=%v", got)
	}
	if launchStarted(nil) != true || launchStarted(exec.ErrNotFound) != false {
		t.Fatal("changed definite outcomes")
	}
}

func TestRecoveryCombinesOverlappingRecipients(t *testing.T) {
	r, restart := newUsageRig(t)
	r.out(time.Time{})
	r.admit(t, "first")
	r.gate.send = func(context.Context, *Config, client.WakeLocation, string) error { return errors.New("offline") }
	r.now = r.now.Add(time.Hour)
	r.fine(90)
	r.admit(t, "first")
	restart()
	r.out(time.Time{})
	r.admit(t, "first")
	restart()
	r.fine(90)
	r.admit(t, "first")
	if got := r.takeSent(); got != "coord out, coord out, coord back" {
		t.Fatal(got)
	}
}

// A coordinator whose chat stalls must not hold up anybody's wake.
func TestStalledUsageNoticeDoesNotBlockWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newUsageRig(t)
		r.gate.background = func(send func()) { go send() }
		send, stalled := r.gate.send, make(chan struct{})
		calls := 0
		r.gate.send = func(ctx context.Context, c *Config, l client.WakeLocation, text string) error {
			calls++
			<-stalled
			return send(ctx, c, l, text)
		}
		r.fine(12)
		for _, chat := range []string{"a", "b", "c"} {
			if wait := r.gate.admit(t.Context(), chat); wait != 0 {
				t.Fatalf("%s held for %v", chat, wait)
			}
			synctest.Wait()
		}
		if calls != 1 {
			t.Fatalf("%d notices in flight, want one", calls)
		}
		// Usage runs out while the first warning is still on its way.
		r.now = r.now.Add(time.Minute)
		r.out(r.now.Add(time.Hour))
		if r.gate.admit(t.Context(), "a") <= 0 {
			t.Fatal("wake sent without usage")
		}
		close(stalled)
		synctest.Wait()
		if got := r.takeSent(); got != "coord low, coord out" {
			t.Fatal(got)
		}
		r.now = r.now.Add(time.Hour + time.Minute)
		r.fine(90)
		r.gate.admit(t.Context(), "a")
		synctest.Wait()
		if got := r.takeSent(); got != "coord back" {
			t.Fatal(got)
		}
	})
}

// Usage can come back while the notice that it ran out is still being sent.
func TestOutageNoticeOverlappingRecoveryIsFollowedUp(t *testing.T) {
	r, _ := newUsageRig(t)
	send := r.gate.send
	r.gate.send = func(ctx context.Context, c *Config, l client.WakeLocation, text string) error {
		if !r.usage.out {
			return send(ctx, c, l, text)
		}
		r.now = r.now.Add(time.Hour)
		r.fine(90)
		r.gate.admit(t.Context(), "a")
		return send(ctx, c, l, text)
	}
	r.out(r.now.Add(time.Hour))
	r.admit(t, "a")
	if got := r.takeSent(); got != "coord out, coord back" {
		t.Fatal(got)
	}
}
