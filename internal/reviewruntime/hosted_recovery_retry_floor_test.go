package reviewruntime

import (
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestHostedRecoveryRetryPreservesProvenFloor(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, c := range []struct {
		label string
		hint  int64
		floor time.Duration
		want  int64
	}{
		{"legacy hint only", 3600, 0, 3600},
		{"later floor rounds up", 60, time.Hour + time.Millisecond, 3601},
		{"expired floor preserves hint", 60, -time.Second, 60},
		{"longer hint", 60, time.Second, 60},
	} {
		t.Run(c.label, func(t *testing.T) {
			e := &reviewprovider.Error{RetryAfterSeconds: c.hint}
			if c.floor != 0 {
				e.RetryTiming = reviewprovider.RetryTimingEvidence{State: "proven", NotBefore: now.Add(c.floor)}
			}
			if got := hostedRecoveryRetryAfter(e, now); got != c.want {
				t.Fatalf("retry delay=%d, want %d", got, c.want)
			}
		})
	}
}
