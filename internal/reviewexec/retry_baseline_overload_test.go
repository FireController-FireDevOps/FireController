package reviewexec

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

// A saturated reader pool during preparation's retry-baseline read must be
// retried: callers turn a remaining overload into a daemon restart (6 Dec 2026).
func TestRetryBaselineRetriesReaderSaturation(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	receipt := f.enqueue(t, attemptProject, "baseline-overload", "cli", 2, 1)
	f.store.DB().SetMaxOpenConns(1)
	conn, err := f.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(2500 * time.Millisecond)
		conn.Close()
		close(released)
	}()
	anchor, err := f.e.RetryBaseline(t.Context(), attemptProject, receipt.ID)
	<-released
	if err != nil || anchor != nil {
		t.Fatal("retry baseline did not survive reader saturation", anchor, err)
	}
}

func TestRetryBaselineLocalBudgetPreservesOverload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		err := retryBaselineWithinBudget(t.Context(), func(ctx context.Context) error {
			calls++
			if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(start.Add(30*time.Second)) {
				t.Fatal("retry changed its aggregate deadline", deadline)
			}
			return core.Fail("overloaded", "Synthetic local contention.", 503)
		})
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "overloaded" || failure.Status != 503 {
			t.Fatal("local retry exhaustion lost overload classification", err)
		}
		if calls < 2 || time.Since(start) != 30*time.Second || t.Context().Err() != nil {
			t.Fatal("local retry budget is not independent of the live parent", calls, time.Since(start))
		}
	})
}

func TestRetryBaselinePreservesParentCancellationAndReadErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			parent func() (context.Context, context.CancelFunc)
			want   error
		}{
			{"cancel", func() (context.Context, context.CancelFunc) { return context.WithCancel(t.Context()) }, context.Canceled},
			{"deadline", func() (context.Context, context.CancelFunc) { return context.WithTimeout(t.Context(), time.Second) }, context.DeadlineExceeded},
		} {
			parent, cancel := tc.parent()
			err := retryBaselineWithinBudget(parent, func(context.Context) error {
				if tc.want == context.Canceled {
					cancel()
				}
				return core.Fail("overloaded", "Synthetic local contention.", 503)
			})
			cancel()
			if !errors.Is(err, tc.want) {
				t.Fatal(tc.name, "parent cancellation was reclassified", err)
			}
		}
		for _, want := range []error{nil, context.DeadlineExceeded, core.Fail("storage_unavailable", "Synthetic read fault.", 500)} {
			if err := retryBaselineWithinBudget(t.Context(), func(context.Context) error { return want }); err != want {
				t.Fatal("unrelated read result changed", err, want)
			}
		}
	})
}
