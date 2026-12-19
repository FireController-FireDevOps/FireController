package historycollect

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestCollectionWaitNotificationChecksObservationDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		delta   time.Duration
		expired bool
	}{
		{"before", -time.Nanosecond, false},
		{"exactly_at", 0, true},
		{"after", time.Nanosecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCollectionStoreFixture(t)
			project, worker := f.project(t, "selected/repository")
			scope := f.scope(t, project, worker, f.admin)
			e := f.engine(t)
			receipt := f.enqueue(t, scope, "wait-notification-deadline", Selection{[]int64{47}})
			const duration = time.Minute
			start := time.Now()
			now := start
			deadline := start.Add(duration)
			clock := waitObservationClock{
				now: func() time.Time { return now },
				// Only the notification is ready: leave deadline propagation
				// pending to make the boundary independent of timer scheduling.
				withDeadline: func(parent context.Context, _ time.Time) (context.Context, context.CancelFunc) {
					return context.WithCancel(parent)
				},
			}
			var finalReads []bool
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			got, expired, err := e.waitWithReadAdmission(ctx, scope, receipt.ID, duration,
				func(readCtx context.Context, retryUntil time.Time, read func(context.Context) error) error {
					finalReads = append(finalReads, retryUntil.IsZero())
					if err := read(readCtx); err != nil {
						return err
					}
					if len(finalReads) == 1 {
						// The first pending snapshot finished while in budget.
						// Queue a real postcommit notification for a synthetic
						// collection, then advance only its observation clock.
						if _, err := e.Change(readCtx, scope, receipt.ID, "wait-notification-terminal", "cancel", receipt.Revision); err != nil {
							return err
						}
						now = deadline.Add(tc.delta)
					}
					return nil
				}, clock)
			if err != nil || expired != tc.expired || got.State != "canceled" ||
				got.Revision != receipt.Revision+1 || !slices.Equal(finalReads, []bool{false, tc.expired}) {
				t.Fatalf("got=%+v expired=%v final_reads=%v err=%v", got, expired, finalReads, err)
			}
			collectionWaitCount(t, e, 0)
			if len(f.provider.calls) != 0 {
				t.Fatal("wait called the provider")
			}
		})
	}
}
