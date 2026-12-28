package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBackgroundWriteRawDeadlineProvenance(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	private := errors.New("synthetic independent failure")
	for _, tc := range []struct {
		name string
		err  error
		want backupphase.Stop
	}{
		{"raw deadline", context.DeadlineExceeded, backupphase.TimeoutStop},
		{"wrapped deadline", fmt.Errorf("private wrapper: %w", context.DeadlineExceeded), backupphase.TimeoutStop},
		{"unanimous deadline join", errors.Join(context.DeadlineExceeded, context.DeadlineExceeded), backupphase.TimeoutStop},
		{"deadline with independent failure", errors.Join(context.DeadlineExceeded, private), backupphase.NoStop},
		{"conflicting cancellation and deadline", errors.Join(context.DeadlineExceeded, context.Canceled), backupphase.NoStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := backgroundWriteError(ctx, tc.err)
			if stop := backupphase.Observe(ctx, got, IsClassifiedStorageCancellation); stop != tc.want {
				t.Fatalf("stop=%v want=%v err=%v", stop, tc.want, got)
			}
			code := "overloaded"
			if tc.want == backupphase.NoStop {
				code = "storage_unavailable"
			}
			receiptCode(t, got, code)
			if errors.Is(got, private) || got.Error() == private.Error() {
				t.Fatal("raw independent failure escaped")
			}
		})
	}
}

func TestBackgroundWriteDeadlineBeforeCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture := &writeBoundaryFixture{}
		db := sql.OpenDB(writeBoundaryConnector{fixture})
		defer db.Close()
		store := &Store{writer: db, admission: make(chan struct{}, 1)}
		deadline, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		callbackEntered := false
		commitStarted, err := store.BackgroundWriteCommitStarted(deadline, func(ctx context.Context, tx *sql.Tx) error {
			callbackEntered = true
			<-ctx.Done()
			return nil
		})
		if !callbackEntered || commitStarted || fixture.commits.Load() != 0 {
			t.Fatalf("callback ran=%v commit started=%v driver commits=%d", callbackEntered, commitStarted, fixture.commits.Load())
		}
		receiptCode(t, err, "overloaded")
		if stop := backupphase.Observe(t.Context(), err, IsClassifiedStorageCancellation); stop != backupphase.TimeoutStop {
			t.Fatalf("stop=%v want timeout err=%v", stop, err)
		}
	})
}

func TestBackgroundWriteSanitizesDriverFailures(t *testing.T) {
	private := errors.New("synthetic independent driver failure")
	for _, tc := range []struct {
		name       string
		closed     bool
		commitErr  error
		wantCommit bool
	}{
		{name: "closed writer pool", closed: true},
		{name: "unknown commit error", commitErr: private, wantCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &writeBoundaryFixture{commitErr: tc.commitErr}
			db := sql.OpenDB(writeBoundaryConnector{fixture})
			defer db.Close()
			if tc.closed {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			store := &Store{writer: db, admission: make(chan struct{}, 1)}
			called := false
			started, err := store.BackgroundWriteCommitStarted(t.Context(), func(context.Context, *sql.Tx) error {
				called = true
				return nil
			})
			if called != !tc.closed || started != tc.wantCommit || (fixture.commits.Load() == 1) != tc.wantCommit {
				t.Fatalf("callback=%v commitStarted=%v driver commits=%d", called, started, fixture.commits.Load())
			}
			receiptCode(t, err, "storage_unavailable")
			if errors.Is(err, private) || err.Error() == private.Error() || err.Error() == "sql: database is closed" {
				t.Fatal("raw driver error escaped")
			}
			if stop := backupphase.Observe(t.Context(), err, IsClassifiedStorageCancellation); stop != backupphase.NoStop {
				t.Fatalf("independent failure became stop=%v", stop)
			}
		})
	}
}
