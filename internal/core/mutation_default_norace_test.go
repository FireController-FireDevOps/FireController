//go:build !race

package core

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestDefaultForegroundWorkBudgetRollsBackAtTwoSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, scope, _ := streamFixture(t)
		start := time.Now()
		got, err := s.Mutate(t.Context(), scope, Mutation{
			Operation: "deadline.probe", Target: "probe", Key: "default-work-budget",
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			deadline, ok := ctx.Deadline()
			if !ok || deadline.Sub(start) != 2*time.Second {
				t.Fatalf("foreground deadline = %v (present %t), want exactly 2s", deadline.Sub(start), ok)
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('test-work-budget','pending')"); err != nil {
				return nil, err
			}
			<-ctx.Done()
			// Even a callback that returns success after expiry may not commit.
			return struct{}{}, nil
		})
		var failure *mutationOverload
		if len(got) != 0 || !errors.As(err, &failure) || failure.stage != "apply" ||
			failure.cause != "deadline" || time.Since(start) != 2*time.Second {
			t.Fatalf("foreground write returned %s, %v after %v", got, err, time.Since(start))
		}
		var rows int
		if err := s.DB().QueryRow("SELECT count(*) FROM metadata WHERE key='test-work-budget'").Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("expired write changed metadata: %d, %v", rows, err)
		}
		if err := s.DB().QueryRow("SELECT count(*) FROM receipts").Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("expired write retained a receipt: %d, %v", rows, err)
		}
	})
}
