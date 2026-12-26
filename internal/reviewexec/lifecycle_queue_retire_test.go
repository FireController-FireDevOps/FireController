package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestLifecycleQueueCloseOnlyWithdrawsUndispatchedPriorRequests(t *testing.T) {
	f := supervisorFixture(t)
	f.configure(t, otherAttemptProject, "other-account", 0, false)
	started := f.enqueue(t, attemptProject, "lifecycle-started", "hosted", 2, 1)
	attempt := f.start(t, attemptProject, started)
	queued := f.enqueue(t, attemptProject, "lifecycle-queued", "cli", 2, 1)
	other := f.enqueue(t, otherAttemptProject, "lifecycle-other-project", "cli", 2, 1)
	// Put the read boundary comfortably beyond the prior timestamp and make
	// the already-created fixture's newer request clearly outside that read.
	observedAt := time.Now().Add(time.Second).UTC()
	retire := func() []string {
		t.Helper()
		var ids []string
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			ids, _, err = f.e.retireClosedTarget(ctx, tx, attemptProject, 2, "closed", observedAt.Format(time.RFC3339Nano), "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := retire(); len(ids) != 1 || ids[0] != queued.ID {
		t.Fatalf("retired the wrong requests: %v", ids)
	}
	late := f.enqueue(t, attemptProject, "lifecycle-newer", "cli", 2, 1)
	if _, err := f.store.DB().Exec(`UPDATE review_operations SET created_at=?,updated_at=? WHERE id=?`,
		observedAt.Add(time.Second).Format(time.RFC3339Nano), observedAt.Add(time.Second).Format(time.RFC3339Nano), late.ID); err != nil {
		t.Fatal(err)
	}
	if ids := retire(); len(ids) != 0 {
		t.Fatalf("repeated close withdrew another request: %v", ids)
	}
	for _, want := range []struct{ id, project, token, state, reason, attempt string }{
		{queued.ID, attemptProject, f.writer, "cancelled", "target_closed", ""},
		{started.ID, attemptProject, f.writer, "preparing", "", attempt.ID},
		{late.ID, attemptProject, f.writer, "queued", "", ""},
		{other.ID, otherAttemptProject, f.other, "queued", "", ""},
	} {
		got, err := f.e.ReadOperation(t.Context(), f.scope(t, want.project, want.token, false), want.id)
		if err != nil || got.State != want.state || got.Reason != want.reason || got.AttemptID != want.attempt {
			t.Fatalf("operation did not keep its expected state: %+v, %v", got, err)
		}
	}
}

func TestLifecycleRetirementUsesExactSubMillisecondBoundary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{{"strictly before", -time.Nanosecond}, {"equal", 0}, {"strictly after", time.Nanosecond}} {
		t.Run(tc.name, func(t *testing.T) {
			f := supervisorFixture(t)
			observed := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond).Add(200 * time.Microsecond)
			queued := f.enqueue(t, attemptProject, "precision-queued", "cli", 2, 1)
			stamp := observed.Add(tc.offset).Format(time.RFC3339Nano)
			if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_operations SET created_at=?,updated_at=? WHERE id=?`, stamp, stamp, queued.ID); err != nil {
				t.Fatal(err)
			}
			var ids []string
			if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				var err error
				ids, _, err = f.e.retireClosedTarget(ctx, tx, attemptProject, 2, "merged", observed.Format(time.RFC3339Nano), "")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.offset < 0 {
				if len(ids) != 1 || ids[0] != queued.ID {
					t.Fatalf("expected strictly older operation %q; got %v", queued.ID, ids)
				}
			} else if got := cliWaitRead(t, f, queued.ID); len(ids) != 0 || got.State != "queued" {
				t.Fatalf("touched exact/later boundary: %v, %+v", ids, got)
			}
		})
	}
}

func TestLifecycleTerminalWithdrawalRotatesRefusedCandidatesAndPreservesHistory(t *testing.T) {
	f, a, _, _ := queuedCooldown(t)
	healthy := f.enqueue(t, attemptProject, "terminal-tail", "cli", 2, 1)
	ctx := t.Context()
	older := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if err := f.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for i := range lifecycleRetirePageSize {
			id := fmt.Sprintf("review_operation_%032x", i)
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_operations
 (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
 SELECT ?,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,?,state,revision,reason,attempt_id,?,?,capability_fingerprint,policy_revision
 FROM review_operations WHERE id=?`, id, []byte("fixture"), older, older, healthy.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	run := func(after string) ([]string, string, error) {
		var ids []string
		var next string
		err := f.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			ids, next, err = f.e.retireClosedTarget(ctx, tx, attemptProject, 2, "closed", at, after)
			return err
		})
		return ids, next, err
	}
	first, cursor, err := run("")
	if err != nil || len(first) != 0 || cursor != fmt.Sprintf("review_operation_%032x", lifecycleRetirePageSize-1) {
		t.Fatalf("refused prefix failed to advance: %v %q %v", first, cursor, err)
	}
	next, cursor, err := run(cursor)
	if err != nil || len(next) != 1 || next[0] != healthy.ID || cursor != "" {
		t.Fatalf("remaining page lost or rewrote unrelated effort: %v %q %v", next, cursor, err)
	}
	got, err := readOperationIdentity(ctx, f.store.DB(), attemptProject, a.OperationID)
	if err != nil || got.State != "queued" || got.AttemptID != "" {
		t.Fatalf("detached previously-admitted attempt was withdrawn: %+v %v", got, err)
	}
}

func TestLifecycleTerminalWithdrawalPreservesWriteFailure(t *testing.T) {
	f := supervisorFixture(t)
	queued := f.enqueue(t, attemptProject, "terminal-write-failure", "cli", 2, 1)
	if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_terminal_test_write BEFORE UPDATE OF state ON review_operations
 WHEN NEW.state='cancelled' BEGIN SELECT RAISE(ABORT,'ordinary local fixture refusal'); END`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	err := f.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('terminal-publication-fixture','retained')`); err != nil {
			return err
		}
		_, _, err := f.e.retireClosedTarget(ctx, tx, attemptProject, 2, "closed", time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano), "")
		return err
	})
	if err == nil {
		t.Fatal("storage write error was swallowed")
	}
	var marker int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key='terminal-publication-fixture'`).Scan(&marker); err != nil || marker != 0 {
		t.Fatalf("failed write did not roll back its transaction: marker=%d err=%v", marker, err)
	}
	got, err := readOperationIdentity(ctx, f.store.DB(), attemptProject, queued.ID)
	if err != nil || got.State != "queued" {
		t.Fatalf("failed mutation changed the candidate: %+v %v", got, err)
	}
}

func TestLifecycleRetirementAdvancesFullRefusedPage(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	previous := int64(1)
	if _, err := f.e.Configure(t.Context(), f.scope(t, attemptProject, f.admin, true), "retirement-single-target", Configuration{ExpectedRevision: &previous, CapabilityID: "test-capability", Mode: "independent", Queue: []int64{2}, Channels: []string{"cli", "hosted"}}); err != nil {
		t.Fatal(err)
	}
	healthy := f.enqueue(t, attemptProject, "retire-healthy-tail", "cli", 2, 2)
	ids := make([]string, lifecycleRetirePageSize+1)
	ids[lifecycleRetirePageSize] = healthy.ID
	clock := &lifecycleTestClock{now: time.Now().UTC()}
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		// Current enqueue deduplicates. Exercise retained anomalous rows
		// separately from the healthy request created by the real writer.
		for i := range lifecycleRetirePageSize {
			id := fmt.Sprintf("review_operation_%032x", i)
			if id >= healthy.ID {
				t.Fatal("synthetic refused prefix must sort before the healthy operation")
			}
			ids[i] = id
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_operations
 (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
 SELECT ?,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,?,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision
 FROM review_operations WHERE id=?`, id, []byte("fixture"), healthy.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	options, err := lifecycleOptions([]LifecycleSyncOptions{{Now: clock.Now}})
	if err != nil {
		t.Fatal(err)
	}
	schedule := newLifecycleSchedule(options)
	pull := lifecyclePull(2)
	pull.State, pull.Merged = "closed", true
	pull.MergedAt = clock.Now().Add(-time.Minute).Format(time.RFC3339Nano)
	reader := refreshTestReader{pull: func(context.Context, string, int64) (reviewprovider.Pull, error) { return pull, nil }}
	claim := func() *lifecycleTarget {
		t.Helper()
		target, err := f.e.claimLifecycle(t.Context(), map[string]TargetReader{"test-capability": &reader}, schedule)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}
	observe := func(target *lifecycleTarget) {
		t.Helper()
		if target == nil || target.number != 2 {
			t.Fatalf("expected scheduled PR, got %+v", target)
		}
		if err := f.e.observeLifecycle(t.Context(), *target, schedule); err != nil {
			t.Fatal(err)
		}
	}
	observe(claim())
	key := lifecycleKey{attemptProject, 2}
	due := schedule.due[key]
	if due.terminalRetireAfter != ids[lifecycleRetirePageSize-1] || !due.next.Equal(clock.Now().Add(options.ClosedInterval)) {
		t.Fatalf("refused page requires a new observation at closed cadence without a wake: %+v", due)
	}
	if got := cliWaitRead(t, f, healthy.ID); got.State != "queued" {
		t.Fatalf("first bounded observation processed the tail early: %+v", got)
	}
	clock.Add(options.ClosedInterval - time.Nanosecond)
	if claim() != nil {
		t.Fatal("continued before the next ordinary observation became due")
	}
	clock.Add(time.Nanosecond)
	observe(claim())
	if got := cliWaitRead(t, f, healthy.ID); got.State != "cancelled" || got.Reason != "target_merged" {
		t.Fatalf("next eligible observation did not withdraw the healthy tail: %+v", got)
	}
	if due = schedule.due[key]; due.terminalRetireAfter != "" || !due.next.Equal(clock.Now().Add(options.MergedInterval)) {
		t.Fatalf("completed sweep did not restore normal cadence: %+v", due)
	}
	if n := attemptCount(t, f.store, "SELECT count(*) FROM review_operations WHERE state='queued' AND project_id=? AND pull_number=2", attemptProject); n != lifecycleRetirePageSize {
		t.Fatalf("refused candidates were changed: %d still queued", n)
	}
}
