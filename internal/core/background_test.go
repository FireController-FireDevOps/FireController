package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestBackgroundWriteLogsSanitizedStorageFailure(t *testing.T) {
	store, _, _ := streamFixture(t)
	out := backgroundDiagnosticWriter{entered: make(chan struct{}), release: make(chan struct{}, 1), logs: make(mutationTestLog, 2)}
	setTestDefaultLogger(t, slog.New(slog.NewJSONHandler(out, nil)))
	defer close(out.release)
	results := make(chan error, 1)
	go func() {
		results <- store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "SELECT * FROM private_missing_fixture_table")
			return err
		})
	}()
	select {
	case <-out.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("storage diagnostic did not reach the blocked sink")
	}
	var err error
	select {
	case err = <-results:
	case <-time.After(time.Second):
		t.Fatal("BackgroundWrite waited for the diagnostic sink")
	}
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "storage_unavailable" {
		t.Fatalf("expected unchanged public storage error, got %v", err)
	}
	// Release the writer once the caller has returned; cleanup also releases it
	// if the bounded wait fails.
	out.release <- struct{}{}
	var raw string
	select {
	case raw = <-out.logs:
	case <-time.After(3 * time.Second):
		t.Fatal("sanitized diagnostic did not finish")
	}
	var observation struct {
		Message     string `json:"msg"`
		Stage       string `json:"stage"`
		Cause       string `json:"cause"`
		Code        int    `json:"sqlite_code"`
		PrimaryCode int    `json:"sqlite_primary_code"`
	}
	if err := json.Unmarshal([]byte(raw), &observation); err != nil {
		t.Fatal(err)
	}
	if observation.Message != "background_write_failed" || observation.Stage != "apply" ||
		observation.Cause != "sqlite" || observation.Code != 1 || observation.PrimaryCode != 1 {
		t.Fatalf("unexpected storage diagnostic %+v", observation)
	}
	if strings.Contains(raw, "private_missing_fixture_table") || strings.Contains(err.Error(), "private_missing_fixture_table") {
		t.Fatal("database details leaked")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = store.BackgroundWrite(ctx, func(context.Context, *sql.Tx) error { return nil })
	if !errors.As(err, &failure) || failure.Code != "overloaded" {
		t.Fatalf("ordinary cancellation should retain overload semantics without a storage failure log, got %v", err)
	}
}

type backgroundDiagnosticWriter struct {
	entered, release chan struct{}
	logs             mutationTestLog
}

func (w backgroundDiagnosticWriter) Write(b []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.logs.Write(b)
}

// A prior successful read does not authorize a later write after a grant
// changes. The same transaction must check the retained scope and accept only
// its current permission; no explicit mutation receipt is created.
func TestWriteAfterReadRechecksAuthorityAndRollsBack(t *testing.T) {
	store, scope, _ := streamFixture(t)
	called := 0
	apply := func(ctx context.Context, tx *sql.Tx) error {
		called++
		_, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('test-after-read','settled') ON CONFLICT(key) DO NOTHING")
		return err
	}
	if err := store.Read(t.Context(), scope, func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec("UPDATE grants SET can_write=0 WHERE credential_id='credential' AND project_id='project'"); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteAfterRead(t.Context(), scope, apply); err == nil || called != 0 {
		t.Fatalf("stale scope applied: err=%v calls=%d", err, called)
	} else {
		receiptCode(t, err, "forbidden")
	}
	if _, err := store.DB().Exec("UPDATE grants SET can_write=1 WHERE credential_id='credential' AND project_id='project'"); err != nil {
		t.Fatal(err)
	}
	stronger := scope
	stronger.admin = true
	if err := store.WriteAfterRead(t.Context(), stronger, apply); err == nil || called != 0 {
		t.Fatalf("management scope was weakened: err=%v calls=%d", err, called)
	} else {
		receiptCode(t, err, "forbidden")
	}
	for i := 0; i < 2; i++ {
		if err := store.WriteAfterRead(t.Context(), scope, apply); err != nil {
			t.Fatal(err)
		}
	}
	if called != 2 {
		t.Fatalf("idempotent callback calls=%d", called)
	}
	if err := store.WriteAfterRead(t.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM metadata WHERE key='test-after-read'"); err != nil {
			return err
		}
		return Fail("validation_failed", "fixture refused", 400)
	}); err == nil {
		t.Fatal("callback refusal was lost")
	} else {
		receiptCode(t, err, "validation_failed")
	}
	var value string
	if err := store.DB().QueryRow("SELECT value FROM metadata WHERE key='test-after-read'").Scan(&value); err != nil || value != "settled" {
		t.Fatalf("callback rollback changed retained state: %q, %v", value, err)
	}
	var receipts int
	if err := store.DB().QueryRow("SELECT count(*) FROM receipts").Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("implicit receipt created explicit replay history: %d, %v", receipts, err)
	}
}
