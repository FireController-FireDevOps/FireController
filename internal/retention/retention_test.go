package retention

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func retentionLeaseTestDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// TempDir inherits the umask. A lease refuses group-writable parents.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRetentionFirstAndRepeatCadence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		interval   time.Duration
		firstDelay time.Duration
		busySkips  int
		dryRun     bool
		failPass   bool
	}{
		{"default", DefaultInterval, 5 * time.Minute, 0, true, false},
		{"short_interval", 2 * time.Minute, 2 * time.Minute, 0, false, false},
		{"five_minute_interval", 5 * time.Minute, 5 * time.Minute, 0, true, false},
		{"initial_busy", DefaultInterval, 5 * time.Minute, 2, true, false},
		{"failed_first_pass", DefaultInterval, 5 * time.Minute, 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := retentionLeaseTestDir(t)
				path := filepath.Join(dir, "phase.lock")
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
				store, err := core.Open(t.Context(), filepath.Join(dir, "state"))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				if err = reviews.EnsureSchema(t.Context(), store); err != nil {
					t.Fatal(err)
				}
				if err = jobs.EnsureSchema(t.Context(), store); err != nil {
					t.Fatal(err)
				}
				// Omitting the diagnostics table produces a genuine failed phase
				// that still completes and records a report.
				if !tc.failPass {
					if _, err = store.DB().Exec(`DROP TABLE IF EXISTS review_selection_decision_history; CREATE TABLE review_selection_decision_history(sequence INTEGER PRIMARY KEY,last_seen_at TEXT NOT NULL)`); err != nil {
						t.Fatal(err)
					}
				} else if _, err = store.DB().Exec(`DROP TABLE review_selection_decision_history`); err != nil {
					t.Fatal(err)
				}
				var release func()
				if tc.busySkips > 0 {
					release, err = backupphase.Acquire(t.Context(), path)
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if release != nil {
							release()
						}
					}()
				}
				cfg := Config{Interval: tc.interval, DryRun: tc.dryRun, ReviewHistory: DefaultHistory, JobHistory: DefaultHistory, Diagnostics: DefaultDiagnostics, PhaseLease: path}
				ctx, cancel := context.WithCancel(t.Context())
				reportEvents := make(chan Report, 4)
				failureEvents := make(chan error, 4)
				var reports []Report
				var failures []error
				start := time.Now()
				done := Run(ctx, store, cfg, func(r Report) { reportEvents <- r }, func(err error) { failureEvents <- err })
				defer func() {
					cancel()
					<-done
				}()
				synctest.Wait()
				advance := func(d time.Duration) {
					time.Sleep(d)
					synctest.Wait()
					for len(reportEvents) > 0 {
						reports = append(reports, <-reportEvents)
					}
					for len(failureEvents) > 0 {
						failures = append(failures, <-failureEvents)
					}
				}
				assertNoPass := func() {
					t.Helper()
					if len(reports) != 0 || len(failures) != 0 {
						t.Fatalf("unexpected reports or failures: %+v, %v", reports, failures)
					}
					var count int
					if err := store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key=?`, LastPassKey).Scan(&count); err != nil || count != 0 {
						t.Fatalf("unexpected durable report: count=%d, err=%v", count, err)
					}
				}
				advance(tc.firstDelay - time.Nanosecond)
				assertNoPass()
				for range tc.busySkips {
					advance(time.Nanosecond)
					assertNoPass()
					advance(tc.firstDelay - time.Nanosecond)
					assertNoPass()
				}
				if release != nil {
					release()
					release = nil
				}
				advance(time.Nanosecond)
				firstAt := start.Add(time.Duration(tc.busySkips+1) * tc.firstDelay)
				wantError := ""
				if tc.failPass {
					wantError = "diagnostics_failed"
				}
				if len(reports) != 1 || len(failures) != 0 {
					t.Fatalf("first pass reports or failures: %+v, %v", reports, failures)
				}
				if r := reports[0]; r.StartedAt != stamp(firstAt) || r.FinishedAt != stamp(firstAt) || r.DryRun != tc.dryRun || r.Error != wantError {
					t.Fatalf("unexpected first report: %+v", r)
				}
				var raw string
				if err := store.DB().QueryRow(`SELECT value FROM metadata WHERE key=?`, LastPassKey).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(reports[0])
				if err != nil || raw != string(want) {
					t.Fatalf("first report not persisted: %s, %v", raw, err)
				}
				advance(tc.interval - time.Nanosecond)
				if len(reports) != 1 || len(failures) != 0 {
					t.Fatalf("pass repeated before configured interval: %+v, %v", reports, failures)
				}
				advance(time.Nanosecond)
				if len(reports) != 2 || len(failures) != 0 || reports[1].StartedAt != stamp(firstAt.Add(tc.interval)) {
					t.Fatalf("unexpected repeat cadence: %+v, %v", reports, failures)
				}
			})
		})
	}
}

func TestRetentionLeaseErrorAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// A missing preprovisioned lease reports an error without opening a DB.
		cfg := Config{Interval: DefaultInterval, ReviewHistory: DefaultHistory, JobHistory: DefaultHistory, Diagnostics: DefaultDiagnostics, PhaseLease: filepath.Join(t.TempDir(), "missing.lock")}
		failures := make(chan error, 4)
		done := Run(ctx, nil, cfg, func(r Report) { t.Errorf("lease error emitted report: %+v", r) }, func(err error) { failures <- err })
		requireLeaseError := func() {
			t.Helper()
			select {
			case err := <-failures:
				if !errors.Is(err, backupphase.ErrInvalid) {
					t.Fatalf("unexpected lease error: %v", err)
				}
			default:
				t.Fatal("scheduled lease error was lost")
			}
		}
		synctest.Wait()
		time.Sleep(5*time.Minute - time.Nanosecond)
		synctest.Wait()
		if len(failures) != 0 {
			t.Fatal("lease error before the first attempt")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		requireLeaseError()
		time.Sleep(DefaultInterval - time.Nanosecond)
		synctest.Wait()
		if len(failures) != 0 {
			t.Fatal("lease error repeated before the configured interval")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		requireLeaseError()
		cancel()
		<-done
		if len(failures) != 0 {
			t.Fatal("shutdown emitted an unscheduled lease error")
		}
	})
}

func TestRetentionDisabled(t *testing.T) {
	if done := Run(t.Context(), nil, Config{}, func(r Report) { t.Errorf("disabled worker emitted report: %+v", r) }, func(err error) { t.Errorf("disabled worker emitted failure: %v", err) }); done != nil {
		t.Fatal("disabled worker started")
	}
}

func TestRetentionBusyLeaseDoesNotRecordOrTouchDB(t *testing.T) {
	path := filepath.Join(retentionLeaseTestDir(t), "phase.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	release, err := backupphase.Acquire(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err = backupphase.TryAcquire(t.Context(), path); !errors.Is(err, backupphase.ErrBusy) {
		t.Fatal(err)
	}
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := Config{Interval: DefaultInterval, ReviewHistory: DefaultHistory, JobHistory: DefaultHistory, Diagnostics: DefaultDiagnostics, PhaseLease: path}
	r, skip, err := RunPass(t.Context(), store, cfg, time.Now())
	if err != nil || !skip || r.StartedAt != "" {
		t.Fatal(r, skip, err)
	}
	var count int
	if err = store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key=?`, LastPassKey).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestRetentionDiagnosticsExactCutoffAndDryRun(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err = store.DB().Exec(`DROP TABLE IF EXISTS review_selection_decision_history; CREATE TABLE review_selection_decision_history(sequence INTEGER PRIMARY KEY,last_seen_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	ahead := time.FixedZone("ahead", 2*60*60)
	behind := time.FixedZone("behind", -2*60*60)
	for i, at := range []time.Time{
		base.Add(-time.Nanosecond),
		base,
		base.Add(time.Nanosecond),
		base.Add(-time.Nanosecond).In(ahead),
		base.In(behind),
		base.Add(time.Nanosecond).In(behind),
	} {
		if _, err = store.DB().Exec(`INSERT INTO review_selection_decision_history VALUES(?,?)`, i+1, at.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	p := &pass{store: store, dryRun: true, deleted: map[string]int64{}}
	const table = "review_selection_decision_history"
	if err = pruneDiagnostics(t.Context(), p, base); err != nil || p.deleted[table] != 2 {
		t.Fatal(p.deleted, err)
	}
	var remaining int
	if err = store.DB().QueryRow(`SELECT count(*) FROM review_selection_decision_history`).Scan(&remaining); err != nil || remaining != 6 {
		t.Fatal(remaining, err)
	}
	p.dryRun = false
	p.deleted = map[string]int64{}
	if err = pruneDiagnostics(t.Context(), p, base); err != nil || p.deleted[table] != 2 {
		t.Fatal(p.deleted, err)
	}
	if err = store.DB().QueryRow(`SELECT count(*) FROM review_selection_decision_history`).Scan(&remaining); err != nil || remaining != 4 {
		t.Fatal(remaining, err)
	}
	var survivors string
	if err = store.DB().QueryRow(`SELECT group_concat(sequence) FROM (SELECT sequence FROM review_selection_decision_history ORDER BY sequence)`).Scan(&survivors); err != nil || survivors != "2,3,5,6" {
		t.Fatalf("wrong cutoff survivors: %s: %v", survivors, err)
	}
	if reportFinish(base, base.Add(-time.Second)) != stamp(base) {
		t.Fatal("backdated status")
	}
}

func TestRetentionIncrementalReclamation(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mode := func() int {
		t.Helper()
		var n int
		if err := store.DB().QueryRow(`PRAGMA auto_vacuum`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := mode(); got != 2 {
		t.Fatal("fixture did not initialize incremental reclamation", got)
	}
	if _, err = store.DB().Exec(`CREATE TABLE synthetic_free_space(x BLOB);
WITH RECURSIVE n(k) AS (VALUES(1) UNION ALL SELECT k+1 FROM n WHERE k<64)
INSERT INTO synthetic_free_space SELECT zeroblob(131072) FROM n;
DELETE FROM synthetic_free_space`); err != nil {
		t.Fatal(err)
	}
	pages := func() int {
		t.Helper()
		var n int
		if err := store.DB().QueryRow(`PRAGMA freelist_count`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := pages()
	if before < 2000 {
		t.Fatal("fixture did not create a multi-step freelist", before)
	}
	if err = reclaim(t.Context(), &pass{store: store}, 1); err != nil {
		t.Fatal(err)
	}
	after := pages()
	if removed := before - after; removed < 1 || removed > 2000 || after == 0 {
		t.Fatalf("one vacuum batch must reclaim 1â€“2000 pages and leave work: before=%d after=%d", before, after)
	}
	if err = reclaim(t.Context(), &pass{store: store}, vacuumBatches); err != nil || pages() != 0 {
		t.Fatal("not fully reclaimed", err)
	}
}

func TestRetentionRejectsInvalidIntervalOnceAndRequiresLease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "phase.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Interval: -time.Second, ReviewHistory: DefaultHistory, JobHistory: DefaultHistory, Diagnostics: DefaultDiagnostics, PhaseLease: path}
	var failures []error
	if done := Run(t.Context(), nil, cfg, nil, func(err error) { failures = append(failures, err) }); done != nil || len(failures) != 1 {
		t.Fatalf("invalid config scheduled work or reported wrong count: done=%v failures=%v", done, failures)
	}
	var fail *core.Error
	if !errors.As(failures[0], &fail) || fail.Code != "configuration_invalid" {
		t.Fatal(failures[0])
	}
	cfg.Interval = DefaultInterval
	cfg.PhaseLease = ""
	if _, skip, err := RunPass(t.Context(), nil, cfg, time.Now()); !skip || !errors.As(err, &fail) || fail.Code != "configuration_invalid" {
		t.Fatalf("missing lease did not refuse before touching storage: skip=%v err=%v", skip, err)
	}
}

func TestRetentionPreservesLatestRetirementWithoutMembership(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := reviews.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	put := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	put("INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p-retire','Fixture',1,'test/retirement')")
	first, second, third := core.NewID("review_snapshot"), core.NewID("review_snapshot"), core.NewID("review_snapshot")
	at := time.Now()
	old := stamp(at.Add(-2 * DefaultHistory))
	put(`INSERT INTO review_snapshots VALUES
	('p-retire',?,1,1,'fixture',?,?,printf('%064d',1)),
	('p-retire',?,2,1,'fixture',?,?,printf('%064d',2)),
	('p-retire',?,3,1,'fixture',?,?,printf('%064d',3))`, first, old, old, second, old, old, third, old, old)
	queue, err := reviews.RetainQueueMembership(ctx, store.DB(), "p-retire", nil)
	if err != nil {
		t.Fatal(err)
	}
	put(`INSERT INTO review_queue_snapshots(project_id,snapshot_id,queue_version)
	VALUES('p-retire',?,?),('p-retire',?,?),('p-retire',?,?)`, first, queue, second, queue, third, queue)
	put("INSERT INTO review_workspace VALUES('p-retire',3,?)", third)
	put("INSERT INTO review_retired_versions VALUES('p-retire',7,1,'defunct',0),('p-retire',7,3,'superseded',1),('p-retire',8,2,'defunct',0)")
	put("INSERT INTO review_retired_memberships VALUES('p-retire',7,1,2,1,0),('p-retire',8,2,3,2,0),('p-retire',7,3,NULL,3,0)")
	put("INSERT INTO review_current_retired VALUES('p-retire',7,3,0)")
	put(`INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at)
	VALUES('p-retire','review.observed',?,1,'fixture','{}',?)`, first, old)
	cutoff := at.Add(-DefaultHistory)
	dry := &pass{store: store, dryRun: true, deleted: map[string]int64{}}
	if err := pruneReviewHistory(ctx, dry, cutoff); err != nil || dry.deleted["review_retired_versions"] != 1 ||
		dry.deleted["review_snapshots"] != 1 || dry.deleted["events"] != 0 {
		t.Fatalf("dry run did not identify obsolete retirement and snapshot without deleting the project event: deleted=%v err=%v", dry.deleted, err)
	}
	p := &pass{store: store, deleted: map[string]int64{}}
	if err := pruneReviewHistory(ctx, p, cutoff); err != nil || p.deleted["review_retired_versions"] != 1 ||
		p.deleted["review_snapshots"] != 1 || p.deleted["events"] != 0 {
		t.Fatalf("did not prune the obsolete retirement and snapshot without deleting the project event: deleted=%v err=%v", p.deleted, err)
	}
	var retainedEvents int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM events WHERE project_id='p-retire' AND event_type='review.observed' AND resource_id=? AND revision=1`, first).Scan(&retainedEvents); err != nil || retainedEvents != 1 {
		t.Fatalf("project replay event was not retained: count=%d err=%v", retainedEvents, err)
	}
	for number, want := range map[int]string{7: "superseded", 8: "defunct"} {
		var reason string
		var count int
		var owner bool
		if err := store.DB().QueryRowContext(ctx, `SELECT max(reason),count(*),max(delivery_owned) FROM review_retired_versions WHERE project_id='p-retire' AND number=?`, number).Scan(&reason, &count, &owner); err != nil || reason != want || count != 1 || owner != (number == 7) {
			t.Fatalf("pull #%d lost its latest reason: reason=%q count=%d err=%v", number, reason, count, err)
		}
	}
	var memberships int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM review_retired_memberships WHERE project_id='p-retire' AND number=8`).Scan(&memberships); err != nil || memberships != 0 {
		t.Fatalf("expired membership remains: count=%d err=%v", memberships, err)
	}
	if err := reviews.ValidateHistoryReferences(ctx, store.DB()); err != nil {
		t.Fatal(err)
	}
	if err := reviews.ValidateDeliveryQueueReadiness(ctx, store.DB()); err != nil {
		t.Fatal(err)
	}
}

func TestPositiveProjectionDryCountsAndIndexedMembershipPage(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := reviews.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	put := func(q string, a ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	put("INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Fixture',1,'test/retention')")
	first, second, third := core.NewID("review_snapshot"), core.NewID("review_snapshot"), core.NewID("review_snapshot")
	at := stamp(time.Now())
	put(`INSERT INTO review_snapshots VALUES
 ('p',?,1,1,'fixture',?,?,printf('%064d',1)),('p',?,2,1,'fixture',?,?,printf('%064d',2)),
 ('p',?,3,1,'fixture',?,?,printf('%064d',3))`, first, at, at, second, at, at, third, at, at)
	put("INSERT INTO review_workspace VALUES('p',3,?)", third)
	put(`INSERT INTO review_size_completions VALUES('p',1,1,2,1),('p',1,2,NULL,0),
    ('p',2,1,3,1),('p',2,3,NULL,0)`)
	put(`INSERT INTO review_topology_claims VALUES('p','delivery',0,'old',1,2,1,0),('p','delivery',0,'crossing',1,3,1,0),
    ('p','delivery',0,'current',1,NULL,1,0)`)
	for _, k := range historyKinds {
		query := historyMembershipShiftSQL(k)
		rows, err := store.DB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, "p", int64(2), BatchRows/3)
		if err != nil {
			t.Fatal(err)
		}
		used := false
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(detail, "TEMP B-TREE") {
				t.Fatalf("%s unexpectedly sorts: %s", k.members, detail)
			}
			used = used || strings.Contains(detail, k.members+"_snapshot_start") && strings.Contains(detail, "start_revision<?")
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil || !used {
			t.Fatalf("%s did not seek by start: %v", k.members, err)
		}
	}
	checkCounts := func(p *pass) {
		t.Helper()
		if err := pruneReviewProjections(ctx, p, "p", 2); err != nil || p.deleted["review_size_completions"] != 1 || p.deleted["review_topology_claims"] != 1 {
			t.Fatalf("dry=%t counts=%v err=%v", p.dryRun, p.deleted, err)
		}
	}
	checkCounts(&pass{store: store, dryRun: true, deleted: map[string]int64{}})
	var count int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM metadata WHERE key=?", core.ReviewHistoryFloorPrefix+"p").Scan(&count); err != nil || count != 0 {
		t.Fatalf("dry-run published the floor: %d %v", count, err)
	}
	put("INSERT INTO metadata VALUES(?,'2')", core.ReviewHistoryFloorPrefix+"p")
	checkCounts(&pass{store: store, deleted: map[string]int64{}})
	for table, want := range map[string]int{"review_size_completions": 3, "review_topology_claims": 2} {
		if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM "+ident(table)).Scan(&count); err != nil || count != want {
			t.Fatalf("%s count=%d want=%d err=%v", table, count, want, err)
		}
	}
}

func TestPositiveProjectionDryCountsActiveQueueLinks(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := reviews.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	put := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	put("INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Fixture',1,'test/retention')")
	first, second := core.NewID("review_snapshot"), core.NewID("review_snapshot")
	at := stamp(time.Now())
	put(`INSERT INTO review_snapshots VALUES
 ('p',?,1,1,'fixture',?,?,printf('%064d',1)),('p',?,2,1,'fixture',?,?,printf('%064d',2))`, first, at, at, second, at, at)
	put("INSERT INTO review_workspace VALUES('p',2,?)", second)
	put("INSERT INTO review_active_queue_versions(project_id,id,member_count) VALUES('p',printf('%064d',0),0)")
	put(`INSERT INTO review_active_queue_snapshots(project_id,snapshot_id,version_id,snapshot_revision)
 VALUES('p',?,printf('%064d',0),1),('p',?,printf('%064d',0),2)`, first, second)
	dry := &pass{store: store, dryRun: true, deleted: map[string]int64{}}
	if err := pruneReviewProjections(ctx, dry, "p", 2); err != nil || dry.deleted["review_active_queue_projection"] != 1 {
		t.Fatalf("estimate must count only the below-floor link: counts=%v err=%v", dry.deleted, err)
	}
	var links, versions int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*),count(DISTINCT version_id) FROM review_active_queue_snapshots WHERE project_id='p'`).Scan(&links, &versions); err != nil || links != 2 || versions != 1 {
		t.Fatalf("dry run must retain both links and their shared version: links=%d versions=%d err=%v", links, versions, err)
	}
}

func TestPositiveDiagnosticRetentionPastProtectedPage(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cutoff := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	cutoffLocal := time.FixedZone("behind", -2*60*60)
	if _, err := store.DB().ExecContext(ctx, `DROP TABLE IF EXISTS review_selection_decision_history; CREATE TABLE review_selection_decision_history(sequence INTEGER PRIMARY KEY,last_seen_at TEXT NOT NULL);
 WITH RECURSIVE recent(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM recent WHERE n<?)
 INSERT INTO review_selection_decision_history(sequence,last_seen_at) SELECT n,? FROM recent`, BatchRows+1, cutoff.Add(time.Nanosecond).In(cutoffLocal).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, "INSERT INTO review_selection_decision_history VALUES(?,?)", BatchRows+2, cutoff.Add(-time.Nanosecond).In(cutoffLocal).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dry       bool
		removed   int64
		remaining int
	}{{true, 1, BatchRows + 2}, {false, 1, BatchRows + 1}, {false, 0, BatchRows + 1}} {
		p := &pass{store: store, dryRun: tc.dry, deleted: map[string]int64{}, yield: time.Millisecond}
		if err := pruneDiagnostics(ctx, p, cutoff); err != nil || p.deleted["review_selection_decision_history"] != tc.removed {
			t.Fatalf("dry=%t counts=%v err=%v", tc.dry, p.deleted, err)
		}
		var count int
		if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM review_selection_decision_history").Scan(&count); err != nil || count != tc.remaining {
			t.Fatalf("dry=%t remaining=%d want=%d err=%v", tc.dry, count, tc.remaining, err)
		}
	}
}

func TestRetentionMovesInstalledNonworkerFrontWithRunMembership(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := reviews.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Fixture',1,'example/retention')`,
		`INSERT INTO review_snapshots VALUES
 ('p','s1',1,1,'fixture','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',printf('%064d',1)),
 ('p','s2',2,1,'fixture','2026-01-02T00:00:00Z','2026-01-02T00:00:00Z',printf('%064d',2))`,
		`INSERT INTO review_run_versions VALUES
 ('p','enrolled',1,10,'producer','enrolled','cli','','','','completed',1,1,'','',0,0,0,1,0,'[]'),
 ('p','unenrolled',1,11,'producer','unenrolled','cli','','','','completed',1,1,'','',0,0,0,1,0,'[]')`,
		`INSERT INTO review_run_memberships VALUES ('p','enrolled',1,NULL,1,10,0),('p','unenrolled',1,NULL,1,11,0)`,
		`INSERT INTO review_current_runs VALUES ('p','enrolled',1,10,0),('p','unenrolled',1,11,0)`,
		`INSERT INTO review_nonworker_front_pulls VALUES('p',10,1)`,
		`INSERT INTO review_nonworker_run_front VALUES('p',10,'enrolled',1,0,0,0,0)`,
	} {
		if _, err := store.DB().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := reviews.ValidateCurrentNonworkerFront(ctx, store.DB()); err != nil {
		t.Fatalf("ordinary initial projection: %v", err)
	}
	k := historyKind{"review_run_memberships", "review_current_runs", []string{"id"}}
	if err := shiftHistoryMemberships(ctx, &pass{store: store}, k, "p", 2); err != nil {
		t.Fatal(err)
	}
	if err := reviews.ValidateCurrentNonworkerFront(ctx, store.DB()); err != nil {
		t.Fatalf("projection after membership floor moves: %v", err)
	}
	var shifted int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM review_run_memberships
 WHERE project_id='p' AND start_revision=2 AND version_revision=1`).Scan(&shifted); err != nil || shifted != 2 {
		t.Fatalf("both memberships must move while their retained versions stay: count=%d err=%v", shifted, err)
	}
}
