package main

import (
	"context"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"testing"
	"time"
)

func TestWakeDeliveryHoldsActivityThroughConsumptionAndRestoration(t *testing.T) {
	for _, retry := range []bool{true, false} {
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		n := newNotifier(&Config{}, &Worker{Name: "test", key: "wake-delivery"}, nil)
		held := func() {
			if activity.TryLock() {
				activity.Unlock()
				t.Fatal("replacement permitted before the wake finished")
			}
		}
		n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) {
			held()
			return client.WakeInboxDigest{Pending: 1, Oldest: &client.WakeDigestEntry{CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Sender: "Sender"}}, nil
		}
		n.hostLookup = func(context.Context) (client.WakeLocation, error) {
			held()
			return client.WakeLocation{Kind: "codex", Target: "thread"}, nil
		}
		sent, ack := false, false
		n.send = func(context.Context, *Config, client.WakeLocation, string) error {
			held()
			sent = true
			stop()
			if retry {
				return errBusy
			}
			return nil
		}
		n.hostDone = func(wakeBatch) { held(); ack = true }
		n.observe(wakeBatch{hostSequence: 1, messages: 1})
		n.run(ctx)
		stop()
		if !sent || ack == retry || n.outstanding() != retry {
			t.Fatalf("retry=%t send=%t ack=%t pending=%t", retry, sent, ack, n.outstanding())
		}
		if !activity.TryLock() {
			t.Fatal("activity retained after delivery")
		}
		activity.Unlock()
	}
}
