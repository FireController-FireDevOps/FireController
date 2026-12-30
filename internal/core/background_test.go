package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"strings"
	"testing"
)

func TestBackgroundWriteLogsSanitizedStorageFailure(t *testing.T) {
	store, _, _ := streamFixture(t)
	var logs bytes.Buffer
	setTestDefaultLogger(t, slog.New(slog.NewJSONHandler(&logs, nil)))

	err := store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "SELECT * FROM private_missing_fixture_table")
		return err
	})
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "storage_unavailable" {
		t.Fatalf("expected unchanged public storage error, got %v", err)
	}
	var observation struct {
		Message     string `json:"msg"`
		Stage       string `json:"stage"`
		Cause       string `json:"cause"`
		Code        int    `json:"sqlite_code"`
		PrimaryCode int    `json:"sqlite_primary_code"`
	}
	if err := json.Unmarshal(logs.Bytes(), &observation); err != nil {
		t.Fatal(err)
	}
	if observation.Message != "background_write_failed" || observation.Stage != "apply" ||
		observation.Cause != "sqlite" || observation.Code != 1 || observation.PrimaryCode != 1 {
		t.Fatalf("unexpected storage diagnostic %+v", observation)
	}
	if strings.Contains(logs.String(), "private_missing_fixture_table") || strings.Contains(err.Error(), "private_missing_fixture_table") {
		t.Fatal("database details leaked")
	}

	logs.Reset()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = store.BackgroundWrite(ctx, func(context.Context, *sql.Tx) error { return nil })
	if !errors.As(err, &failure) || failure.Code != "overloaded" || logs.Len() != 0 {
		t.Fatalf("ordinary cancellation should retain overload semantics without a storage failure log, got %v", err)
	}
}

// setTestDefaultLogger also restores legacy log's output, which slog.SetDefault can change.
func setTestDefaultLogger(t *testing.T, logger *slog.Logger) {
	t.Helper()
	previous := slog.Default()
	writer, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	slog.SetDefault(logger)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	})
}

func TestWriteAfterReadRechecksAuthorityAndRollsBack(t *testing.T) {
	store, scope, _ := streamFixture(t)
	called := 0
	apply := func(ctx context.Context, tx *sql.Tx) error {
		called++
		_, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('test-after-read','settled') ON CONFLICT(key) DO NOTHING")
		return err
	}
	if _, err := store.DB().Exec("UPDATE grants SET can_manage=1 WHERE credential_id='credential' AND project_id='project'"); err != nil {
		t.Fatal(err)
	}
	stronger := scope.RequireAdministration()
	if err := store.Read(t.Context(), stronger, func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec("UPDATE grants SET can_manage=0,can_write=0 WHERE credential_id='credential' AND project_id='project'"); err != nil {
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
