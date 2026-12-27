package core

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync/atomic"
	"testing"
)

type writeBoundaryFixture struct {
	commits   atomic.Int32
	commitErr error
}

type writeBoundaryDriver struct{ fixture *writeBoundaryFixture }

func (d writeBoundaryDriver) Open(string) (driver.Conn, error) { return d.fixture, nil }

type writeBoundaryConnector struct{ fixture *writeBoundaryFixture }

func (c writeBoundaryConnector) Connect(context.Context) (driver.Conn, error) {
	return c.fixture, nil
}

func (c writeBoundaryConnector) Driver() driver.Driver {
	return writeBoundaryDriver{c.fixture}
}

func (f *writeBoundaryFixture) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected statement")
}

func (f *writeBoundaryFixture) Close() error              { return nil }
func (f *writeBoundaryFixture) Begin() (driver.Tx, error) { return f, nil }
func (f *writeBoundaryFixture) Rollback() error           { return nil }

func (f *writeBoundaryFixture) Commit() error {
	f.commits.Add(1)
	return f.commitErr
}

func TestBackgroundWriteCommitStarted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cancel     bool
		callback   error
		commit     error
		wantCommit bool
	}{
		{name: "callback refused", callback: errors.New("callback refused")},
		{name: "cancel after callback starts", cancel: true},
		{name: "commit may have persisted", commit: errors.New("commit result unavailable"), wantCommit: true},
		{name: "commit succeeded", wantCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &writeBoundaryFixture{commitErr: tc.commit}
			db := sql.OpenDB(writeBoundaryConnector{fixture})
			t.Cleanup(func() { _ = db.Close() })
			type contextKey struct{}
			store := &Store{writer: db, admission: make(chan struct{}, 1), transactionContext: func(ctx context.Context) context.Context {
				return context.WithValue(ctx, contextKey{}, true)
			}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			called := false
			started, err := store.BackgroundWriteCommitStarted(ctx, func(callbackCtx context.Context, tx *sql.Tx) error {
				called = true
				changes, ok := callbackCtx.Value(eventChangesKey{}).(*eventChanges)
				if callbackCtx.Value(contextKey{}) != true || !ok || changes.tx != tx {
					t.Fatal("callback context or transaction-bound events were lost")
				}
				if tc.cancel {
					cancel()
				}
				return tc.callback
			})
			if !called || started != tc.wantCommit || (fixture.commits.Load() == 1) != tc.wantCommit {
				t.Fatalf("callback=%v commit started=%v driver commits=%d", called, started, fixture.commits.Load())
			}
			if wantErr := tc.cancel || tc.callback != nil || tc.commit != nil; (err != nil) != wantErr {
				t.Fatalf("error=%v, want error=%v", err, wantErr)
			}
		})
	}
}
