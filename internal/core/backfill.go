package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// Online backfills fill derived data for rows that existed before a schema
// step, after the daemon starts serving, in short batches that share the one
// writer with live traffic. The schema step stays small (DDL plus a pending
// marker), so a large retained history cannot push startup past its
// per-domain deadline or block a deploy. See docs/hosting.md#online-backfills.
//
// Contract for one backfill:
//   - The schema step that creates the need appends BackfillPendingSQL(name)
//     to its statements, so the pending marker commits with the new schema. A
//     new database never has old rows and never gets a marker.
//   - From the same release on, every live writer also writes the derived
//     data, so only rows older than the step can be missing it.
//   - Batch walks source keys in ascending bytewise order, strictly after the
//     cursor, and is idempotent per key: a live writer may already have
//     written some of them, and retention may have removed others. Its cursor
//     representation must be valid UTF-8, preserving key order and identity
//     without lossy conversion through the pending marker's JSON encoding.
//   - Readers stay correct while it runs: a reader uses the derived data for a
//     key only when BackfillCovered says so, and otherwise derives the answer
//     from the source rows as the old code did.
//   - The marker is deleted in the same transaction as the last batch. Remove
//     the backfill and the readers' fallback once that has happened live.

// BackfillPrefix keys the pending marker of each unfinished backfill in the
// metadata table. An absent marker means the backfill is complete or was
// never needed.
const BackfillPrefix = "backfill:"

// DefaultBackfillBatchSize is the most keys one batch processes when a
// backfill does not choose its own size.
const DefaultBackfillBatchSize = 500

// backfillTargetBatch is the write time a batch aims under. The runner halves
// the batch when one takes longer and grows it back when batches are quick.
// It is far below the 2 s write budget so a live write never waits long.
const backfillTargetBatch = 200 * time.Millisecond

// backfillMaxCursor bounds a stored cursor, keeping the marker small.
const backfillMaxCursor = 1024

var backfillName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Backfill is one resumable online backfill.
type Backfill struct {
	// Name is stable across releases: it keys the pending marker.
	Name string
	// BatchSize is the most keys one batch processes; zero selects
	// DefaultBackfillBatchSize. The runner may use fewer.
	BatchSize int
	// Batch processes up to limit source keys strictly after `after` in
	// ascending bytewise order, writing their derived rows in tx. It returns
	// the last key it processed (a valid UTF-8 cursor), how many it processed,
	// and whether no keys remain after it. It runs inside one short write
	// transaction with the pending marker update, so a crash or cancellation
	// loses nothing.
	Batch func(ctx context.Context, tx *sql.Tx, after string, limit int) (last string, processed int, done bool, err error)
}

// BackfillState is a pending backfill's stored progress.
type BackfillState struct {
	Cursor    string    `json:"cursor"`
	Rows      int64     `json:"rows"`
	Batches   int64     `json:"batches"`
	StartedAt time.Time `json:"started_at,omitzero"`
}

// BackfillEvent reports one backfill's progress to the daemon log.
type BackfillEvent struct {
	Name     string        `json:"name"`
	State    string        `json:"state"` // "complete" or "retrying"
	Rows     int64         `json:"rows"`
	Batches  int64         `json:"batches"`
	Elapsed  time.Duration `json:"elapsed_ns"`
	Limit    int           `json:"limit,omitempty"`
	Failures int           `json:"failures,omitempty"`
	Err      error         `json:"-"`
}

// BackfillPendingSQL is the statement a schema step appends to record that
// rows older than the step need the named backfill. It is constant SQL for a
// validated name; an invalid name panics at package initialization of the
// caller, never at runtime.
func BackfillPendingSQL(name string) string {
	if !backfillName.MatchString(name) {
		panic("invalid backfill name " + name)
	}
	return `INSERT INTO metadata(key,value) VALUES('` + BackfillPrefix + name + `','{"cursor":""}')`
}

// BackfillQuery is the read side a reader passes to BackfillCovered: a
// transaction, connection or database handle.
type BackfillQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// BackfillPending reports whether the named backfill still has work, and its
// stored progress when it does.
func BackfillPending(ctx context.Context, q BackfillQuery, name string) (bool, BackfillState, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, BackfillPrefix+name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, BackfillState{}, nil
	}
	if err != nil {
		return false, BackfillState{}, err
	}
	state, err := decodeBackfillState(raw)
	if err != nil {
		return false, BackfillState{}, err
	}
	return true, state, nil
}

// BackfillCovered reports whether a reader may trust the named backfill's
// derived data for key: the backfill is complete, or it has already passed
// key. Keys after the cursor may still lack derived data, so the reader falls
// back to the source rows for them. Read the answer in the same transaction
// as the derived data so the two agree.
func BackfillCovered(ctx context.Context, q BackfillQuery, name, key string) (bool, error) {
	pending, state, err := BackfillPending(ctx, q, name)
	if err != nil || !pending {
		return !pending, err
	}
	return state.Cursor != "" && key <= state.Cursor, nil
}

func decodeBackfillState(raw string) (BackfillState, error) {
	var state BackfillState
	// encoding/json alone silently substitutes U+FFFD for malformed Unicode.
	// Refuse a lossy marker rather than resuming from a different bytewise key.
	if strictjson.Validate([]byte(raw)) != nil || json.Unmarshal([]byte(raw), &state) != nil || len(state.Cursor) > backfillMaxCursor || state.Rows < 0 || state.Batches < 0 {
		return BackfillState{}, Fail("schema_invalid", "A pending backfill marker is invalid.", 500)
	}
	return state, nil
}

// CheckBackfills refuses a database that holds a pending backfill this binary
// does not know, or an invalid marker. Readers of an unknown backfill would
// trust incomplete derived data, so startup fails closed, as it does for a
// newer domain schema. Run it after every schema step, before serving.
func (s *Store) CheckBackfills(ctx context.Context, known []Backfill) error {
	names := make(map[string]bool, len(known))
	for _, b := range known {
		if !backfillName.MatchString(b.Name) || b.Batch == nil || b.BatchSize < 0 || names[b.Name] {
			return Fail("configuration_invalid", "A registered backfill is invalid or duplicated.", 500)
		}
		names[b.Name] = true
	}
	rows, err := s.db.QueryContext(ctx, `SELECT substr(key,?),value FROM metadata WHERE key GLOB ?`, len(BackfillPrefix)+1, BackfillPrefix+"*")
	if err != nil {
		return storageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, raw string
		if err := rows.Scan(&name, &raw); err != nil {
			return storageError(err)
		}
		if !names[name] {
			return Fail("schema_unsupported", "The database has a pending backfill this service does not know; use a compatible binary.", 500)
		}
		if _, err := decodeBackfillState(raw); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return storageError(err)
	}
	return nil
}

// RunBackfills drives every pending backfill to completion in the background,
// one at a time, until ctx ends. Failures are reported and retried with
// backoff; they never stop the daemon, because readers stay correct without
// the derived data. The channel closes when the runner has stopped.
func (s *Store) RunBackfills(ctx context.Context, backfills []Backfill, report func(BackfillEvent)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, b := range sortedBackfills(backfills) {
			if err := s.runBackfill(ctx, b, report, true); err != nil {
				return
			}
		}
	}()
	return done
}

// CompleteBackfills runs every pending backfill to completion in the
// foreground, for planned offline maintenance. It returns the first failure
// that persists after shrinking batches to one key.
func (s *Store) CompleteBackfills(ctx context.Context, backfills []Backfill, report func(BackfillEvent)) error {
	for _, b := range sortedBackfills(backfills) {
		if err := s.runBackfill(ctx, b, report, false); err != nil {
			return err
		}
	}
	return nil
}

func sortedBackfills(backfills []Backfill) []Backfill {
	sorted := append([]Backfill(nil), backfills...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	return sorted
}

// backfillMaxFailures is how many consecutive failures a foreground run
// tolerates at a one-key batch before it gives up.
const backfillMaxFailures = 5

func (s *Store) runBackfill(ctx context.Context, b Backfill, report func(BackfillEvent), background bool) error {
	if report == nil {
		report = func(BackfillEvent) {}
	}
	maximum := b.BatchSize
	if maximum <= 0 {
		maximum = DefaultBackfillBatchSize
	}
	limit := maximum
	started := time.Now()
	failures := 0
	oneKeyFailures := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var finished bool
		var state BackfillState
		batchStarted := time.Now()
		err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			finished, state, err = backfillBatch(ctx, tx, b, limit)
			return err
		})
		elapsed := time.Since(batchStarted)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures++
			if limit > 1 {
				limit /= 2
			} else {
				oneKeyFailures++
				if !background && oneKeyFailures >= backfillMaxFailures {
					return err
				}
			}
			// Report the first failure, then at doubling counts, so a lasting
			// fault stays visible without a log line every minute.
			if failures&(failures-1) == 0 || failures%64 == 0 {
				report(BackfillEvent{Name: b.Name, State: "retrying", Elapsed: time.Since(started), Limit: limit, Failures: failures, Err: err})
			}
			backoff := min(time.Minute, 100*time.Millisecond<<min(failures, 10))
			if !background {
				// Shrinking a foreground batch is already a different attempt.
				// Only repeated failures at one key need increasing delays.
				backoff = 100 * time.Millisecond << oneKeyFailures
			}
			if !sleepContext(ctx, backoff) {
				return ctx.Err()
			}
			continue
		}
		failures = 0
		oneKeyFailures = 0
		if finished {
			if state.Batches > 0 {
				report(BackfillEvent{Name: b.Name, State: "complete", Rows: state.Rows, Batches: state.Batches, Elapsed: time.Since(started)})
			}
			return nil
		}
		switch {
		case elapsed > backfillTargetBatch && limit > 1:
			limit /= 2
		case elapsed < backfillTargetBatch/4 && limit < maximum:
			limit = min(maximum, limit*2)
		}
		// Leave the writer idle at least as long as the batch held it, so live
		// writes keep at least half of the writer while a backfill runs.
		if !sleepContext(ctx, max(elapsed, 10*time.Millisecond)) {
			return ctx.Err()
		}
	}
}

// backfillBatch runs one batch inside the caller's write transaction and
// stores the advanced cursor, or deletes the marker when no keys remain.
func backfillBatch(ctx context.Context, tx *sql.Tx, b Backfill, limit int) (bool, BackfillState, error) {
	pending, state, err := BackfillPending(ctx, tx, b.Name)
	if err != nil || !pending {
		return true, state, err
	}
	last, processed, done, err := b.Batch(ctx, tx, state.Cursor, limit)
	if err != nil {
		return false, state, err
	}
	// A failed cursor validation rolls back all writes performed by the batch,
	// even a final batch, before a changed cursor or marker deletion commits.
	if !utf8.ValidString(last) {
		return false, state, Fail("schema_invalid", "A backfill batch returned a cursor that is not valid UTF-8.", 500)
	}
	if processed < 0 || processed > limit || (processed > 0 && last <= state.Cursor) || len(last) > backfillMaxCursor || (processed == 0 && !done) {
		return false, state, Fail("schema_invalid", "A backfill batch did not advance its cursor.", 500)
	}
	if state.StartedAt.IsZero() {
		state.StartedAt = time.Now().UTC()
	}
	state.Batches++
	state.Rows += int64(processed)
	if processed > 0 {
		state.Cursor = last
	}
	if done {
		_, err = tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, BackfillPrefix+b.Name)
		return true, state, err
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return false, state, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE metadata SET value=? WHERE key=?`, string(raw), BackfillPrefix+b.Name)
	return false, state, err
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
