package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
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
			ids, _, err = f.e.retireLifecycleQueued(ctx, tx, attemptProject, 2, "closed", observedAt.Format(time.RFC3339Nano), "")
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

func TestLifecycleRetirementIsolatesMissingDetachedWait(t *testing.T) {
	f, attempt, _, _ := queuedCooldown(t)
	healthy := f.enqueue(t, attemptProject, "healthy-sibling-after-cooldown", "cli", 2, 1)
	if _, err := f.store.DB().Exec(`DELETE FROM review_operation_waits WHERE operation_id=?`, attempt.OperationID); err != nil {
		t.Fatal(err)
	}
	observationsBefore := snapshotTable(t, f, "review_hosted_observations")
	err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('synthetic-verified-publication','committed')`); err != nil {
			return err
		}
		ids, _, err := f.e.retireLifecycleQueued(ctx, tx, attemptProject, 2, "closed", time.Now().Add(time.Minute).Format(time.RFC3339Nano), "")
		if err == nil && (len(ids) != 1 || ids[0] != healthy.ID) {
			t.Errorf("expected only healthy sibling withdrawn, got %v", ids)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var published string
	if err := f.store.DB().QueryRow(`SELECT value FROM metadata WHERE key='synthetic-verified-publication'`).Scan(&published); err != nil || published != "committed" {
		t.Fatalf("unrelated publication did not commit: %v %v", published, err)
	}
	stillQueued, err := readOperationIdentity(t.Context(), f.store.DB(), attemptProject, attempt.OperationID)
	if err != nil || stillQueued.State != "queued" || stillQueued.AttemptID != "" {
		t.Fatalf("broken wait was incorrectly withdrawn: %v %v", stillQueued, err)
	}
	if got := snapshotTable(t, f, "review_hosted_observations"); got != observationsBefore {
		t.Fatal("local refusal changed retained cooldown observations")
	}
	if got := cliWaitRead(t, f, healthy.ID); got.State != "cancelled" || got.Reason != "target_closed" {
		t.Fatalf("healthy withdrawal did not commit: %v", got)
	}
}

func TestLifecycleOpenObservationLeavesRetryFloorForIntentRebinding(t *testing.T) {
	t.Run("automatic selection stays queued", func(t *testing.T) { checkLifecycleOpenIntent(t, true) })
	t.Run("existing rebind retains accounting", func(t *testing.T) { checkLifecycleOpenIntent(t, false) })
}

func checkLifecycleOpenIntent(t *testing.T, automatic bool) {
	t.Helper()
	f, attempt, _, now := cliWaitFixture(t)
	if _, err := f.e.ScheduleCLICooldown(t.Context(), attemptProject, attempt.ID, attempt.Revision); err != nil {
		t.Fatal(err)
	}
	old := cliWaitRead(t, f, attempt.OperationID)
	source := freshIntentSource(old)
	const selection = "review_selection_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if automatic {
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_selections
		 (id,project_id,actor_id,worker_id,channel,configuration_revision,policy_revision,capability_fingerprint,expected_pull_number,state,reason,revision,operation_id,created_at,updated_at)
		 SELECT ?,project_id,actor_id,worker_id,channel,configuration_revision,policy_revision,capability_fingerprint,pull_number,'selected','',2,id,created_at,created_at
		 FROM review_operations WHERE id=?`, selection, old.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_automatic_selections
		 (selection_id,project_id,scheduling_revision,basis_sha256,actor_id,worker_id,credential_id)
		 VALUES (?,?,1,?,?,?,?)`, selection, old.ProjectID, source.HeadSHA+"000000000000000000000000", old.ActorID, old.WorkerID, "synthetic-credential"); err != nil {
				return err
			}
			retained, err := automaticOperationSelection(ctx, tx, old)
			if err != nil || retained != selection {
				t.Fatalf("fixture did not retain automatic intent: %q, %v", retained, err)
			}
		}
		ids, _, err := f.e.retireLifecycleQueued(ctx, tx, attemptProject, old.PullNumber, "open", now.Add(time.Minute).UTC().Format(time.RFC3339Nano), "")
		if len(ids) != 0 {
			t.Errorf("open observation withdrew intent: %v", ids)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := cliWaitRead(t, f, old.ID); got.State != "queued" || got.Wait == nil || got.Wait.RetryNotBefore != old.Wait.RetryNotBefore {
		t.Fatalf("open observation changed queued intent or its floor: %v", got)
	}
	if automatic {
		// Only the scheduler owns the actual automatic authority; this
		// lightweight catalog fixture exercises the lifecycle boundary.
		return
	}
	source.ObservedAt = now.UTC().Format(time.RFC3339Nano)
	next, err := f.e.rebindQueuedIntent(t.Context(), old, source)
	if err != nil {
		t.Fatal(err)
	}
	lineage, err := readIntentLineage(t.Context(), f.store.DB(), attemptProject, next.ID)
	if err != nil || lineage == nil || lineage.RootOperationID != old.ID || lineage.CLIExhaustions != 1 || lineage.NotBefore != old.Wait.RetryNotBefore {
		t.Fatalf("retry floor or accounting lost: %v %v", lineage, err)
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
				ids, _, err = f.e.retireLifecycleQueued(ctx, tx, attemptProject, 2, "merged", observed.Format(time.RFC3339Nano), "")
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

func TestLifecycleRetirementSeparatesIdentityRefusalFromOperationalFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		readErr error
		skip    bool
	}{
		{"stored identity refusal", newStoredUnavailable(storedOperationIdentity, "test retained identity refusal"), true},
		{"malformed wait admission", newStoredUnavailable(storedReviewAdmission, "test retained admission refusal"), true},
		{"storage failure", errors.New("test operational storage failure"), false},
		{"cancelled read", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := supervisorFixture(t)
			refused := f.enqueue(t, attemptProject, "identity-refused", "hosted", 2, 1)
			healthy := f.enqueue(t, attemptProject, "identity-healthy", "cli", 2, 1)
			read := func(ctx context.Context, q EvidenceQuery, project, id string) (Operation, error) {
				if id == refused.ID {
					return Operation{ID: id, ProjectID: project, Channel: "hosted"}, tc.readErr
				}
				return readOperationWithWait(ctx, q, project, id)
			}
			var retired []string
			var retirementErr error
			err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('synthetic-lifecycle-status','verified')`); err != nil {
					return err
				}
				retired, retirementErr = f.e.retireLifecycleCandidates(ctx, tx, attemptProject, []string{refused.ID, healthy.ID}, "target_closed", read)
				return retirementErr
			})
			wantState, wantMarker := "queued", 0
			if tc.skip {
				if err != nil || len(retired) != 1 || retired[0] != healthy.ID {
					t.Fatalf("typed refusal held the healthy withdrawal: %v, %v", retired, err)
				}
				wantState, wantMarker = "cancelled", 1
			} else if err == nil || !errors.Is(retirementErr, tc.readErr) || len(retired) != 0 {
				t.Fatalf("operational error not propagated: %v, retirement=%v, transaction=%v", retired, retirementErr, err)
			}
			var marker int
			if err := f.store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key='synthetic-lifecycle-status'`).Scan(&marker); err != nil || marker != wantMarker {
				t.Fatalf("unexpected publication marker %d, %v", marker, err)
			}
			if got := cliWaitRead(t, f, healthy.ID); got.State != wantState {
				t.Fatalf("healthy operation state=%s, want %s", got.State, wantState)
			}
			if got := cliWaitRead(t, f, refused.ID); got.State != "queued" || got.Reason != "" {
				t.Fatalf("unreadable candidate was falsely withdrawn: %v", got)
			}
		})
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
	if due.retireAfter != ids[lifecycleRetirePageSize-1] || !due.next.Equal(clock.Now().Add(options.ClosedInterval)) {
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
	if due = schedule.due[key]; due.retireAfter != "" || !due.next.Equal(clock.Now().Add(options.MergedInterval)) {
		t.Fatalf("completed sweep did not restore normal cadence: %+v", due)
	}
	if n := attemptCount(t, f.store, "SELECT count(*) FROM review_operations WHERE state='queued' AND project_id=? AND pull_number=2", attemptProject); n != lifecycleRetirePageSize {
		t.Fatalf("refused candidates were changed: %d still queued", n)
	}
}

func TestLifecycleRetirementIsolatesRetainedIdentityTypesAndRecordingTimes(t *testing.T) {
	f := supervisorFixture(t)
	healthy := f.enqueue(t, attemptProject, "retirement-sound-clock", "cli", 2, 1)
	malformed := "review_operation_000000000000000000000000000000aa"
	regressed := "review_operation_000000000000000000000000000000bb"
	created := time.Now().UTC().Add(-time.Second)
	var ids []string
	err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		for _, row := range []struct {
			id      any
			updated string
		}{
			{nil, created.Format(time.RFC3339Nano)},
			{[]byte("review_operation_ffffffffffffffffffffffffffffffff"), created.Format(time.RFC3339Nano)},
			{malformed, "not a recording time"},
			{regressed, created.Add(-time.Nanosecond).Format(time.RFC3339Nano)},
		} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_operations
 (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
 SELECT ?,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,?,?,capability_fingerprint,policy_revision
 FROM review_operations WHERE id=?`, row.id, created.Format(time.RFC3339Nano), row.updated, healthy.ID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO review_operation_waits(operation_id,paused) VALUES(?,1)", malformed); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('synthetic-close-publication','committed')"); err != nil {
			return err
		}
		var err error
		ids, _, err = f.e.retireLifecycleQueued(ctx, tx, attemptProject, 2, "closed", time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano), "")
		return err
	})
	if err != nil || len(ids) != 1 || ids[0] != healthy.ID {
		t.Fatalf("candidate-local corruption held verified publication or healthy retirement: %v %v", ids, err)
	}
	if count := attemptCount(t, f.store, "SELECT count(*) FROM metadata WHERE key='synthetic-close-publication'"); count != 1 {
		t.Fatal("verified publication marker did not commit")
	}
	if count := attemptCount(t, f.store, "SELECT count(*) FROM review_operations WHERE state='queued' AND project_id=? AND pull_number=2", attemptProject); count != 4 {
		t.Fatalf("a refused candidate was modified: %d remain", count)
	}
	if count := attemptCount(t, f.store, "SELECT count(*) FROM review_operation_waits WHERE operation_id=? AND paused=1", malformed); count != 1 {
		t.Fatal("recording refusal modified the existing wait")
	}
	if count := attemptCount(t, f.store, "SELECT count(*) FROM review_operation_waits WHERE operation_id=?", regressed); count != 0 {
		t.Fatal("recording refusal created a wait")
	}
}

func TestLifecycleRetirementIsolatesRevisionExhaustion(t *testing.T) {
	f := supervisorFixture(t)
	exhausted := f.enqueue(t, attemptProject, "exhausted-revision", "hosted", 2, 1)
	healthy := f.enqueue(t, attemptProject, "healthy-revision-sibling", "cli", 2, 1)
	if _, err := f.store.DB().Exec("UPDATE review_operations SET revision=? WHERE id=?", int64(math.MaxInt64), exhausted.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('synthetic-close-publication','committed')"); err != nil {
			return err
		}
		ids, _, err := f.e.retireLifecycleQueued(ctx, tx, attemptProject, 2, "closed", time.Now().Add(time.Minute).Format(time.RFC3339Nano), "")
		if err == nil && (len(ids) != 1 || ids[0] != healthy.ID) {
			t.Errorf("expected only healthy sibling withdrawn, got %v", ids)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var published string
	if err := f.store.DB().QueryRow("SELECT value FROM metadata WHERE key='synthetic-close-publication'").Scan(&published); err != nil || published != "committed" {
		t.Fatalf("close publication did not commit: %q, %v", published, err)
	}
	if got := cliWaitRead(t, f, exhausted.ID); got.State != "queued" || got.Revision != math.MaxInt64 {
		t.Fatalf("exhausted operation changed: %+v", got)
	}
	if got := cliWaitRead(t, f, healthy.ID); got.State != "cancelled" || got.Reason != "target_closed" {
		t.Fatalf("healthy withdrawal did not commit: %+v", got)
	}
}

func TestLifecycleRetirementIsolatesUnsupportedChannel(t *testing.T) {
	for _, target := range []string{"closed", "merged"} {
		t.Run(target, func(t *testing.T) {
			f, original, _, _ := queuedCooldown(t)
			healthy := f.enqueue(t, attemptProject, "healthy-sibling-for-unsupported-channel", "cli", 2, 1)
			if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE review_operations SET channel='invalid' WHERE id=?", original.OperationID); err != nil {
				t.Fatal(err)
			}
			waits := snapshotTable(t, f, "review_hosted_observations")
			err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('synthetic-lifecycle-publication','committed')"); err != nil {
					return err
				}
				ids, _, err := f.e.retireLifecycleQueued(ctx, tx, attemptProject, 2, target, time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano), "")
				if err == nil && (len(ids) != 1 || ids[0] != healthy.ID) {
					t.Errorf("expected only the healthy sibling withdrawn, got %v", ids)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := cliWaitRead(t, f, healthy.ID); got.State != "cancelled" || got.Reason != "target_"+target {
				t.Fatalf("healthy withdrawal did not commit: %+v", got)
			}
			if attemptCount(t, f.store, "SELECT count(*) FROM metadata WHERE key='synthetic-lifecycle-publication' AND value='committed'") != 1 ||
				attemptCount(t, f.store, "SELECT count(*) FROM review_operations WHERE id=? AND state='queued' AND channel='invalid'", original.OperationID) != 1 ||
				snapshotTable(t, f, "review_hosted_observations") != waits {
				t.Fatal("publication rolled back or unsupported operation changed")
			}
		})
	}
}
