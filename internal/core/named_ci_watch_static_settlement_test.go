package core

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
)

// staticNamedCIWatchNotificationDB intentionally provides no transaction
// controls. The notifier must do only DB operations via this handle.
type staticNamedCIWatchNotificationDB struct{ tx *sql.Tx }

func (db staticNamedCIWatchNotificationDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return db.tx.ExecContext(ctx, query, args...)
}
func (db staticNamedCIWatchNotificationDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return db.tx.QueryRowContext(ctx, query, args...)
}

// settleStaticNamedCIWatch only persists an exact match; it does not establish
// successful provider proof. An eventual caller must independently verify
// provider success and supply the exact identity through a trusted bridge.
// None of this is a background or wire entry point.
func (s *Store) settleStaticNamedCIWatch(ctx context.Context, expected staticNamedCIWatch, proven NamedCIWatchIdentity, notify func(context.Context, staticNamedCIWatchNotificationDB, staticNamedCIWatchNotification) error) (NamedCIWatch, error) {
	if notify == nil || !proven.Valid() {
		return NamedCIWatch{}, Fail("validation_failed", "Exact named CI settlement evidence is required.", 400)
	}
	if expected.identity != proven {
		return NamedCIWatch{}, Fail("conflict", "The named CI evidence no longer matches its retained watch.", 409)
	}
	return s.commitStaticNamedCIWatch(ctx, expected, func(NamedCIWatchIdentity) bool { return true },
		func(ctx context.Context, tx *sql.Tx, notice staticNamedCIWatchNotification) error {
			return notify(ctx, staticNamedCIWatchNotificationDB{tx}, notice)
		})
}

func TestNamedCIWatchStaticSettlement(t *testing.T) {
	ctx := context.Background()
	store, id, facts, _ := staticNamedCIWatchFixture(t)
	exec := func(query string) {
		t.Helper()
		if _, err := store.writer.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE fake_notifications(watch TEXT, project TEXT, worker TEXT, stamp TEXT)`)
	expected, err := store.readStaticNamedCIWatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	notify := func(ctx context.Context, db staticNamedCIWatchNotificationDB, n staticNamedCIWatchNotification) error {
		_, err := db.ExecContext(ctx, `INSERT INTO fake_notifications VALUES(?,?,?,?)`, n.watch.ID, n.project, n.worker, *n.watch.SettledAt)
		return err
	}
	assertUnsettled := func() {
		t.Helper()
		var stamp sql.NullString
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT settled_at,(SELECT COUNT(*) FROM fake_notifications) FROM named_ci_watches WHERE id=?`, id).Scan(&stamp, &count); err != nil {
			t.Fatal(err)
		}
		if stamp.Valid || count != 0 {
			t.Fatalf("tentative settlement leaked: stamp=%v count=%d", stamp, count)
		}
	}
	wrong := facts
	wrong.Attempt++
	if _, err := store.settleStaticNamedCIWatch(ctx, expected, wrong, notify); err == nil {
		t.Fatal("wrong exact attempt accepted")
	}
	assertUnsettled()
	for _, pair := range [][2]string{
		{`UPDATE credentials SET revoked=1`, `UPDATE credentials SET revoked=0`},
		{`INSERT INTO worker_pause_state VALUES('p','worker',1,1,'test')`, `UPDATE worker_pause_state SET revision=2,paused=0,reason=''`},
	} {
		exec(pair[0])
		if _, err := store.settleStaticNamedCIWatch(ctx, expected, facts, notify); err == nil {
			t.Fatal("invalidated preflight accepted")
		}
		assertUnsettled()
		exec(pair[1])
	}
	if _, err := store.settleStaticNamedCIWatch(ctx, expected, facts, notify); err == nil {
		t.Fatal("old snapshot accepted after unpausing")
	}
	expected, err = store.readStaticNamedCIWatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fixtureFailure := errors.New("simulated notifier failure after insert")
	failed, err := store.settleStaticNamedCIWatch(ctx, expected, facts, func(ctx context.Context, db staticNamedCIWatchNotificationDB, n staticNamedCIWatchNotification) error {
		if err := notify(ctx, db, n); err != nil {
			return err
		}
		return fixtureFailure
	})
	if !errors.Is(err, fixtureFailure) || failed.SettledAt != nil {
		t.Fatalf("expected no receipt and exact notifier failure: err=%v", err)
	}
	assertUnsettled()

	const workers = 8
	var wg sync.WaitGroup
	type outcome struct {
		watch NamedCIWatch
		err   error
	}
	receipts := make(chan outcome, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w, err := store.settleStaticNamedCIWatch(ctx, expected, facts, notify)
			receipts <- outcome{w, err}
		}()
	}
	close(start)
	wg.Wait()
	close(receipts)
	var count int
	var stored, noticed, project, worker string
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fake_notifications`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("notifications=%d; want one", count)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT settled_at,stamp,project,worker FROM named_ci_watches JOIN fake_notifications ON id=watch WHERE id=?`, id).Scan(&stored, &noticed, &project, &worker); err != nil {
		t.Fatal(err)
	}
	if stored != noticed || project != "p" || worker != "worker" {
		t.Fatal("notification did not match the committed receipt and destination")
	}
	for result := range receipts {
		if result.err != nil || result.watch.ID != id || result.watch.SettledAt == nil || *result.watch.SettledAt != stored {
			t.Fatalf("retry did not preserve original receipt: err=%v", result.err)
		}
	}
	exec(`UPDATE credentials SET revoked=1`)
	if _, err := store.settleStaticNamedCIWatch(ctx, expected, facts, notify); err == nil {
		t.Fatal("revoked retry exposed receipt")
	}
}
