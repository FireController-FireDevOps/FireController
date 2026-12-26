package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// syntheticBackfill derives square(n) for every source row. Source keys are
// fixed-width so bytewise order is numeric order.
type syntheticBackfill struct {
	maxBatch atomic.Int64 // longest batch, ns
	limits   []int
	mu       sync.Mutex
	hook     func(limit int) error
}

func syntheticKey(i int) string { return fmt.Sprintf("k%09d", i) }

func newSyntheticStore(t *testing.T, rows int) *Store {
	t.Helper()
	return newSyntheticStoreAt(t, rows, filepath.Join(t.TempDir(), "private"))
}

func newSyntheticStoreAt(t *testing.T, rows int, dir string) *Store {
	t.Helper()
	store, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	// The schema step: new tables plus the pending marker, in one transaction.
	// Existing rows predate the step and have no derived data.
	err = store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		for _, statement := range []string{
			`CREATE TABLE synthetic_source(id TEXT PRIMARY KEY,n INTEGER NOT NULL) WITHOUT ROWID`,
			`CREATE TABLE synthetic_derived(id TEXT PRIMARY KEY,square INTEGER NOT NULL) WITHOUT ROWID`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bulk-load directly: the synthetic history is larger than one ordinary
	// write may take.
	conn, err := store.writer.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), `WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM seq WHERE i+1<?)
INSERT INTO synthetic_source(id,n) SELECT printf('k%09d',i),i FROM seq`, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), BackfillPendingSQL("synthetic_square")); err != nil {
		t.Fatal(err)
	}
	return store
}

func (b *syntheticBackfill) backfill(size int) Backfill {
	return Backfill{Name: "synthetic_square", BatchSize: size, Batch: func(ctx context.Context, tx *sql.Tx, after string, limit int) (string, int, bool, error) {
		started := time.Now()
		defer func() {
			for d := int64(time.Since(started)); ; {
				old := b.maxBatch.Load()
				if d <= old || b.maxBatch.CompareAndSwap(old, d) {
					break
				}
			}
		}()
		b.mu.Lock()
		b.limits = append(b.limits, limit)
		hook := b.hook
		b.mu.Unlock()
		if hook != nil {
			if err := hook(limit); err != nil {
				return "", 0, false, err
			}
		}
		var last sql.NullString
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT max(id),count(*) FROM (SELECT id FROM synthetic_source WHERE id>? ORDER BY id LIMIT ?)`, after, limit).Scan(&last, &n); err != nil {
			return "", 0, false, err
		}
		if n == 0 {
			return "", 0, true, nil
		}
		// Idempotent per key: live writers already derived newer rows.
		if _, err := tx.ExecContext(ctx, `INSERT INTO synthetic_derived(id,square) SELECT id,n*n FROM synthetic_source WHERE id>? AND id<=? ON CONFLICT(id) DO NOTHING`, after, last.String); err != nil {
			return "", 0, false, err
		}
		return last.String, n, n < limit, nil
	}}
}

// readSquare is the reader contract: trust derived data only where the
// backfill has covered the key, otherwise derive from the source.
func readSquare(ctx context.Context, tx *sql.Tx, key string) (int64, error) {
	covered, err := BackfillCovered(ctx, tx, "synthetic_square", key)
	if err != nil {
		return 0, err
	}
	var square int64
	if covered {
		err = tx.QueryRowContext(ctx, `SELECT square FROM synthetic_derived WHERE id=?`, key).Scan(&square)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT n*n FROM synthetic_source WHERE id=?`, key).Scan(&square)
	}
	return square, err
}

// A large synthetic history (250k rows, more than one write may hold) is
// backfilled online: many short batches, live writes keep their budget, and
// every concurrent read sees the right answer throughout. Takes about a
// second (a few under -race on 50k rows); the pauses between batches are
// deliberate.
func TestBackfillLargeHistoryRunsOnlineAndReadsStayCorrect(t *testing.T) {
	rows := 250_000
	if raceEnabled {
		rows = 50_000 // the race detector slows SQLite about 20 times
	}
	store := newSyntheticStore(t, rows)
	ctx := t.Context()
	synthetic := &syntheticBackfill{}
	if err := store.CheckBackfills(ctx, []Backfill{synthetic.backfill(5000)}); err != nil {
		t.Fatal(err)
	}
	var events []BackfillEvent
	var eventsMu sync.Mutex
	done := store.RunBackfills(ctx, []Backfill{synthetic.backfill(5000)}, func(e BackfillEvent) {
		eventsMu.Lock()
		events = append(events, e)
		eventsMu.Unlock()
	})

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var writes, reads atomic.Int64
	var maxWrite atomic.Int64
	failures := make(chan error, 2)
	wg.Add(2)
	go func() { // a live writer, dual-writing source and derived data
		defer wg.Done()
		for i := rows; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			started := time.Now()
			err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `INSERT INTO synthetic_source(id,n) VALUES(?,?)`, syntheticKey(i), i); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, `INSERT INTO synthetic_derived(id,square) VALUES(?,?)`, syntheticKey(i), int64(i)*int64(i))
				return err
			})
			if err != nil {
				failures <- fmt.Errorf("live write failed during backfill: %w", err)
				return
			}
			if d := int64(time.Since(started)); d > maxWrite.Load() {
				maxWrite.Store(d)
			}
			writes.Add(1)
			time.Sleep(2 * time.Millisecond)
		}
	}()
	go func() { // a live reader over old and new keys
		defer wg.Done()
		random := rand.New(rand.NewPCG(1, 2))
		for {
			select {
			case <-stop:
				return
			default:
			}
			// The writer increments writes only after commit, so every
			// selected key must exist in the ensuing reader snapshot.
			i := random.IntN(rows + int(writes.Load()))
			err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
				got, err := readSquare(ctx, tx, syntheticKey(i))
				if err != nil {
					return fmt.Errorf("read %s during backfill: %w", syntheticKey(i), err)
				}
				if got != int64(i)*int64(i) {
					return fmt.Errorf("read %s = %d during backfill, want %d", syntheticKey(i), got, int64(i)*int64(i))
				}
				return nil
			})
			if err != nil {
				failures <- err
				return
			}
			reads.Add(1)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
		t.Fatal("backfill did not finish")
	}
	close(stop)
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}

	if pending, _, err := BackfillPending(ctx, store.db, "synthetic_square"); err != nil || pending {
		t.Fatal("marker left after completion", pending, err)
	}
	var source, derived, wrong int
	if err := store.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM synthetic_source),(SELECT count(*) FROM synthetic_derived),
 (SELECT count(*) FROM synthetic_source s LEFT JOIN synthetic_derived d USING(id) WHERE d.square IS NOT s.n*s.n)`).Scan(&source, &derived, &wrong); err != nil {
		t.Fatal(err)
	}
	if source != derived || wrong != 0 || source < rows {
		t.Fatalf("derived %d of %d source rows, %d wrong", derived, source, wrong)
	}
	if len(synthetic.limits) < rows/5000 {
		t.Fatalf("backfill ran in %d batches; want small incremental batches", len(synthetic.limits))
	}
	if d := time.Duration(synthetic.maxBatch.Load()); d > time.Second {
		t.Fatalf("one batch held the writer for %s", d)
	}
	if d := time.Duration(maxWrite.Load()); d > time.Second {
		t.Fatalf("a live write took %s while the backfill ran", d)
	}
	if writes.Load() == 0 || reads.Load() == 0 {
		t.Fatal("no live traffic ran alongside the backfill", writes.Load(), reads.Load())
	}
	eventsMu.Lock()
	defer eventsMu.Unlock()
	if len(events) != 1 || events[0].State != "complete" || events[0].Rows < int64(rows) {
		t.Fatalf("backfill events = %+v", events)
	}
	t.Logf("%d rows in %d batches over %s; max batch %s; %d live writes (max %s), %d reads",
		events[0].Rows, events[0].Batches, events[0].Elapsed, time.Duration(synthetic.maxBatch.Load()), writes.Load(), time.Duration(maxWrite.Load()), reads.Load())
}

// A restart (cancellation) resumes from the stored cursor; batches already
// committed are not redone, and nothing is lost or duplicated.
func TestBackfillResumesFromCursorAfterRestart(t *testing.T) {
	store := newSyntheticStore(t, 1000)
	synthetic := &syntheticBackfill{}
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	synthetic.hook = func(int) error {
		if calls++; calls == 4 {
			cancel() // shutdown during the fourth batch: it rolls back
		}
		return nil
	}
	if err := store.CompleteBackfills(ctx, []Backfill{synthetic.backfill(100)}, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled backfill returned", err)
	}
	pending, state, err := BackfillPending(t.Context(), store.db, "synthetic_square")
	if err != nil || !pending || state.Cursor != syntheticKey(299) || state.Rows != 300 || state.Batches != 3 {
		t.Fatalf("stored progress after restart = %v %+v %v", pending, state, err)
	}
	for key, want := range map[string]bool{syntheticKey(0): true, syntheticKey(299): true, syntheticKey(300): false} {
		if covered, err := BackfillCovered(t.Context(), store.db, "synthetic_square", key); err != nil || covered != want {
			t.Fatalf("covered(%s) = %v %v, want %v", key, covered, err, want)
		}
	}
	synthetic.hook = nil
	synthetic.limits = nil
	if err := store.CompleteBackfills(t.Context(), []Backfill{synthetic.backfill(100)}, nil); err != nil {
		t.Fatal(err)
	}
	if len(synthetic.limits) != 8 { // keys 300..999 in batches of 100, the last finds the end
		t.Fatalf("resumed run took %d batches", len(synthetic.limits))
	}
	var derived int
	if err := store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM synthetic_derived`).Scan(&derived); err != nil || derived != 1000 {
		t.Fatal(derived, err)
	}
	if covered, err := BackfillCovered(t.Context(), store.db, "synthetic_square", "zzz"); err != nil || !covered {
		t.Fatal("completed backfill does not cover every key", covered, err)
	}
}

// Slow or failing batches shrink until they fit; quick ones grow back.
func TestBackfillShrinksBatchesThatOverrunAndGrowsBack(t *testing.T) {
	store := newSyntheticStore(t, 100)
	synthetic := &syntheticBackfill{}
	synthetic.hook = func(limit int) error {
		switch {
		case limit > 16:
			return Fail("overloaded", "synthetic overload", 503)
		case limit > 8:
			time.Sleep(backfillTargetBatch + 20*time.Millisecond)
		}
		return nil
	}
	if err := store.CompleteBackfills(t.Context(), []Backfill{synthetic.backfill(64)}, nil); err != nil {
		t.Fatal(err)
	}
	limits := synthetic.limits
	if len(limits) < 5 || limits[0] != 64 || limits[1] != 32 || limits[2] != 16 || limits[3] != 8 {
		t.Fatalf("batch sizes = %v; want 64, 32 (overloaded), 16 (slow), then 8", limits)
	}
	if !slices.Contains(limits[4:], 16) {
		t.Fatalf("batch sizes = %v; quick batches did not grow back", limits)
	}
}

// The foreground failure allowance counts consecutive one-key failures,
// not failures while shrinking larger batches, and resets on progress.
func TestBackfillForegroundOneKeyFailureAllowance(t *testing.T) {
	t.Run("recovers after shrinking and resets on progress", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			store := newSyntheticStore(t, 2)
			synthetic := &syntheticBackfill{}
			streak, successes := 0, 0
			synthetic.hook = func(limit int) error {
				if limit > 1 {
					return errors.New("batch too large")
				}
				if streak < backfillMaxFailures-1 {
					streak++
					return errors.New("transient one-key failure")
				}
				streak = 0
				successes++
				return nil
			}
			if err := store.CompleteBackfills(t.Context(), []Backfill{synthetic.backfill(32)}, nil); err != nil {
				t.Fatal(err)
			}
			// Two successful key batches and the final empty batch.
			if successes != 3 {
				t.Fatalf("successful one-key attempts = %d, want 3", successes)
			}
			if pending, _, err := BackfillPending(t.Context(), store.db, "synthetic_square"); pending || err != nil {
				t.Fatalf("pending marker after recovery = %v, %v", pending, err)
			}
			var derived int
			if err := store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM synthetic_derived`).Scan(&derived); err != nil || derived != 2 {
				t.Fatal(derived, err)
			}
		})
	})
	t.Run("exhausts only after five one-key failures and preserves progress", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			store := newSyntheticStore(t, 2)
			synthetic := &syntheticBackfill{}
			backfill := synthetic.backfill(32)
			if err := store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				_, _, err := backfillBatch(ctx, tx, backfill, 1)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			synthetic.limits = nil
			terminal := errors.New("persistent one-key failure")
			oneKeyAttempts := 0
			synthetic.hook = func(limit int) error {
				if limit > 1 {
					return errors.New("batch too large")
				}
				oneKeyAttempts++
				return terminal
			}
			if err := store.CompleteBackfills(t.Context(), []Backfill{backfill}, nil); !errors.Is(err, terminal) {
				t.Fatalf("foreground returned %v; want %v", err, terminal)
			}
			if oneKeyAttempts != backfillMaxFailures {
				t.Fatalf("one-key attempts = %d, want %d", oneKeyAttempts, backfillMaxFailures)
			}
			if !slices.Equal(synthetic.limits, []int{32, 16, 8, 4, 2, 1, 1, 1, 1, 1}) {
				t.Fatalf("attempted limits = %v", synthetic.limits)
			}
			pending, state, err := BackfillPending(t.Context(), store.db, "synthetic_square")
			if err != nil || !pending || state.Cursor != syntheticKey(0) || state.Rows != 1 || state.Batches != 1 {
				t.Fatalf("progress after retry exhaustion = %v %+v %v", pending, state, err)
			}
		})
	})
}

// A cursor that cannot survive the stored JSON encoding must fail the
// transaction, even when the callback has already written rows or is done.
func TestBackfillRejectsLossyCursorAndResumes(t *testing.T) {
	for _, done := range []bool{false, true} {
		t.Run(fmt.Sprintf("done=%v", done), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			store := newSyntheticStoreAt(t, 2, dir)
			valid := (&syntheticBackfill{}).backfill(1)
			if err := store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				_, _, err := backfillBatch(ctx, tx, valid, 1)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			markerKey := BackfillPrefix + valid.Name
			var before string
			if err := store.db.QueryRowContext(t.Context(), `SELECT value FROM metadata WHERE key=?`, markerKey).Scan(&before); err != nil {
				t.Fatal(err)
			}
			invalid := valid
			invalid.Batch = func(ctx context.Context, tx *sql.Tx, after string, limit int) (string, int, bool, error) {
				if after != syntheticKey(0) {
					return "", 0, false, fmt.Errorf("unexpected cursor: %q", after)
				}
				_, err := tx.ExecContext(ctx, `INSERT INTO synthetic_derived(id,square) VALUES(?,?)`, syntheticKey(1), 1)
				return syntheticKey(1) + string([]byte{0xff}), 1, done, err
			}
			var failure *Error
			err := store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				_, _, err := backfillBatch(ctx, tx, invalid, 1)
				return err
			})
			if !errors.As(err, &failure) || failure.Code != "schema_invalid" {
				t.Fatalf("lossy cursor did not fail closed: %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			store, err = Open(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close() })
			var after string
			if err := store.db.QueryRowContext(t.Context(), `SELECT value FROM metadata WHERE key=?`, markerKey).Scan(&after); err != nil || after != before {
				t.Fatalf("marker changed after failed batch and restart: %q, %v; prior %q", after, err, before)
			}
			var derived int
			if err := store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM synthetic_derived`).Scan(&derived); err != nil || derived != 1 {
				t.Fatalf("failed batch wrote durable rows: %d, %v", derived, err)
			}
			if err := store.CompleteBackfills(t.Context(), []Backfill{valid}, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM synthetic_derived`).Scan(&derived); err != nil || derived != 2 {
				t.Fatalf("valid retry did not finish: %d, %v", derived, err)
			}
			if pending, _, err := BackfillPending(t.Context(), store.db, valid.Name); pending || err != nil {
				t.Fatalf("valid retry left a marker: %v, %v", pending, err)
			}
		})
	}
}

func TestBackfillMarkerRejectsLossyUnicodeButPreservesValidCursors(t *testing.T) {
	for _, raw := range []string{`{"cursor":"` + string([]byte{0xff}) + `"}`, `{"cursor":"\uD800"}`, `{"cursor":"\uDC00"}`} {
		var failure *Error
		if _, err := decodeBackfillState(raw); !errors.As(err, &failure) || failure.Code != "schema_invalid" {
			t.Fatalf("lossy marker accepted: %q, %v", raw, err)
		}
	}
	for raw, want := range map[string]string{
		`{"cursor":""}`:             "",
		`{"cursor":"\uFFFD"}`:       "\uFFFD",
		`{"cursor":"\uD83D\uDE00"}`: "\U0001F600",
	} {
		if got, err := decodeBackfillState(raw); err != nil || got.Cursor != want {
			t.Fatalf("valid marker changed: %q, %q, %v", raw, got.Cursor, err)
		}
	}
}

// Startup refuses a marker this binary does not know or cannot read, and a
// database with no marker needs nothing.
func TestCheckBackfillsFailsClosedOnUnknownMarkers(t *testing.T) {
	store := newSyntheticStore(t, 1)
	known := (&syntheticBackfill{}).backfill(0)
	var failure *Error
	if err := store.CheckBackfills(t.Context(), nil); !errors.As(err, &failure) || failure.Code != "schema_unsupported" {
		t.Fatal("unknown pending backfill accepted", err)
	}
	if err := store.CheckBackfills(t.Context(), []Backfill{known, known}); !errors.As(err, &failure) || failure.Code != "configuration_invalid" {
		t.Fatal("duplicate registration accepted", err)
	}
	if _, err := store.db.ExecContext(t.Context(), `UPDATE metadata SET value='not json' WHERE key=?`, BackfillPrefix+known.Name); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckBackfills(t.Context(), []Backfill{known}); !errors.As(err, &failure) || failure.Code != "schema_invalid" {
		t.Fatal("invalid marker accepted", err)
	}
	if _, err := store.db.ExecContext(t.Context(), `DELETE FROM metadata WHERE key=?`, BackfillPrefix+known.Name); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckBackfills(t.Context(), nil); err != nil {
		t.Fatal("database without markers refused", err)
	}
	if covered, err := BackfillCovered(t.Context(), store.db, known.Name, syntheticKey(0)); err != nil || !covered {
		t.Fatal("absent marker is not complete", covered, err)
	}
	done := store.RunBackfills(t.Context(), []Backfill{known}, nil)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runner with nothing pending did not stop")
	}
}

func TestBackfillForegroundRetryDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newSyntheticStore(t, 1)
		terminal := errors.New("persistent batch failure")
		synthetic := &syntheticBackfill{hook: func(int) error { return terminal }}
		start := time.Now()
		err := store.CompleteBackfills(t.Context(), []Backfill{synthetic.backfill(DefaultBackfillBatchSize)}, nil)
		if !errors.Is(err, terminal) {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 25*time.Second {
			t.Fatalf("foreground retries slept for %v", elapsed)
		}
	})
}
