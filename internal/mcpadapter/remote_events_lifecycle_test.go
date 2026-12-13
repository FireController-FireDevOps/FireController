package mcpadapter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestEventTTLClampsWithoutOverflow(t *testing.T) {
	for _, tc := range []struct {
		ms   int64
		want time.Duration
	}{
		{time.Minute.Milliseconds(), eventMinTTL},
		{(3 * time.Hour).Milliseconds(), 3 * time.Hour},
		{math.MaxInt64, eventMaxTTL},
	} {
		if got := eventTTL(tc.ms); got != tc.want {
			t.Fatalf("ttl = %v; want %v", got, tc.want)
		}
	}
}

func TestEventVerificationCacheEvictsExpiredAndOldEntries(t *testing.T) {
	now := time.Unix(1000, 0)
	d := &eventDispatcher{now: func() time.Time { return now }, verified: map[string]time.Time{}}
	for i := 0; i <= eventVerificationLimit; i++ {
		d.recordCallbackVerification(fmt.Sprint(i))
		now = now.Add(time.Second)
	}
	if len(d.verified) != eventVerificationLimit || d.callbackRecentlyVerified("0") || !d.callbackRecentlyVerified("1") {
		t.Fatal("cache did not retain its bounded set of fresh entries")
	}
	now = now.Add(eventVerificationTTL)
	d.recordCallbackVerification("fresh")
	if len(d.verified) != 1 || !d.callbackRecentlyVerified("fresh") {
		t.Fatal("expired entries were not dropped on insertion")
	}
}

func TestEventStartupResumesWhenStorageRecovers(t *testing.T) {
	attempts := 0
	var started []string
	resumeEventSubscriptions(t.Context(), 0, func(context.Context) ([]core.ConnectorEventSubscription, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("temporarily unavailable")
		}
		return []core.ConnectorEventSubscription{{ID: "existing"}}, nil
	}, func(key core.ConnectorEventKey) { started = append(started, key.ID) })
	if attempts != 2 || len(started) != 1 || started[0] != "existing" {
		t.Fatalf("attempts = %d; resumed = %v", attempts, started)
	}
}

func TestEventExpiryHonorsGrantBoundary(t *testing.T) {
	now := time.Unix(1000, 0)
	sub := core.ConnectorEventSubscription{ExpiresAt: now}
	if eventExpired(sub, now.Add(-time.Millisecond)) || !eventExpired(sub, now) {
		t.Fatal("expiry boundary is not exclusive")
	}
	sub.ExpiresAt = now.Add(time.Hour)
	if eventExpired(sub, now) {
		t.Fatal("a renewed subscription should remain eligible")
	}
}
