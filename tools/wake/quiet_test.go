package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestQuietTimeHoldsWakesAndDeliversThemOnceAfterwards(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursors.json")
	now := time.Date(2026, 12, 22, 22, 0, 0, 0, time.UTC)
	end := now.Add(8 * time.Hour)
	var unreadable error
	var delivered []string
	location := client.WakeLocation{Kind: "claude", Target: "chat"}
	start := func(key string) *notifier {
		n := newNotifier(&Config{SettleSeconds: 20, MinIntervalSeconds: 120}, &Worker{Name: key, key: key}, openCursorStore(path))
		n.now = func() time.Time { return now }
		n.setting = func(_ context.Context, name string) (settingsmodel.Detail, error) {
			if name != settingsmodel.QuietUntil {
				t.Fatalf("read %s", name)
			}
			return settingsmodel.Detail{Value: end.Format(time.RFC3339)}, unreadable
		}
		n.hostLookup = func(context.Context) (client.WakeLocation, error) { return location, nil }
		n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) {
			return client.WakeInboxDigest{Pending: 3, Oldest: &client.WakeDigestEntry{CreatedAt: now.Format(time.RFC3339Nano), Sender: "Scout"}}, nil
		}
		n.send = func(_ context.Context, _ *Config, _ client.WakeLocation, message string) error {
			delivered = append(delivered, message)
			return nil
		}
		return n
	}
	hold := func(n *notifier, saved string) time.Duration {
		t.Helper()
		wait := n.fire(t.Context())
		if wait <= 0 || wait > time.Minute || len(delivered) != 0 || !n.outstanding() || n.state.get(n.worker.key) != saved {
			t.Fatalf("not held: wait %v, delivered %v, cursor %q", wait, delivered, n.state.get(n.worker.key))
		}
		return wait
	}

	n := start("instance/project/worker")
	n.observe(wakeBatch{cursor: "c0"})
	n.observe(wakeBatch{cursor: "c1", messages: 1})
	hold(n, "c0")
	n.observe(wakeBatch{cursor: "c2", messages: 1})
	unreadable = errors.New("storage unavailable")
	hold(n, "c0")
	unreadable = nil

	// The helper restarts meanwhile: the saved position still replays both.
	n = start("instance/project/worker")
	n.observe(wakeBatch{cursor: "c2", messages: 2})
	now = end.Add(-time.Second)
	hold(n, "c0")

	now = end
	for spent := time.Duration(0); len(delivered) == 0; {
		wait := n.fire(t.Context())
		if spent += wait; spent > quietSpread {
			t.Fatalf("still held %v after quiet time", spent)
		}
		now = now.Add(wait)
	}
	if len(delivered) != 1 || !strings.Contains(delivered[0], "3 pending") || n.outstanding() || n.state.get(n.worker.key) != "c2" {
		t.Fatalf("delivered %v, cursor %q", delivered, n.state.get(n.worker.key))
	}

	// Ending it early is noticed, and workers don't all start at once.
	now, end = now.Add(time.Hour), now.Add(9*time.Hour)
	first, second := start("instance/project/one"), start("instance/project/two")
	for _, n := range []*notifier{first, second} {
		n.observe(wakeBatch{cursor: "d1", messages: 1})
		_ = n.fire(t.Context())
	}
	end = now
	if a, b := first.quietWait(t.Context()), second.quietWait(t.Context()); a == b {
		t.Fatalf("both workers wake after %v", a)
	}
	now = end.Add(quietSpread)
	if first.fire(t.Context()) != 0 || len(delivered) != 2 {
		t.Fatalf("an early end was not noticed: %v", delivered)
	}
}
