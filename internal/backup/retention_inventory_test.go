package backup

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/maintenance"
	"github.com/FireController-FireDevOps/FireController/internal/retention"
)

func TestRetentionMetadataDistinguishesCancellationFromCorruption(t *testing.T) {
	f := newRestoreFixture(t)
	if _, err := f.store.DB().Exec(`INSERT INTO metadata(key,value) VALUES('retention:last_pass','invalid')`); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	backupCode(t, validateRetentionMetadata(cancelled, f.store.DB()), "backup_unavailable")
	backupCode(t, validateRetentionMetadata(t.Context(), f.store.DB()), "backup_invalid")
}

// A live retention pass that pruned superseded Hosted captures reports them;
// that report must not make the source invalid for startup or backup.
func TestRetentionReportAcceptsHostedCapturePrune(t *testing.T) {
	report := `{"started_at":"2026-12-04T10:38:31.823613242Z","finished_at":"2026-12-04T10:38:36.097079283Z","dry_run":false,"deleted":{"events":9,"hosted_capture_files":5861},"error":""}`
	if !validRetentionReport(report) {
		t.Fatal("hosted capture prune report refused")
	}
}

// A pass that failed at any step must not stop the next start or backup.
func TestRetentionReportAcceptsEveryStepFailure(t *testing.T) {
	f := newRestoreFixture(t)
	cfg := maintenance.Passes(f.store, f.dir, retention.Config{})
	// RunPass omits optional zero counters. Include every name reported
	// by the real cleanups even if no eligible records remain.
	now := time.Now().UTC()
	counts, err := cfg.Internals(t.Context(), now, true)
	if err != nil {
		t.Fatal(err)
	}
	stamp := now.Format(time.RFC3339Nano)
	report := retention.Report{StartedAt: stamp, FinishedAt: stamp, Deleted: counts}
	for _, step := range cfg.StepNames() {
		report.Error = step + "_failed"
		raw, err := json.Marshal(report)
		if err != nil || !validRetentionReport(string(raw)) {
			t.Fatalf("report refused after a failed step %s: %s, %v", step, raw, err)
		}
	}
}

// Exercise the actual writer. A dry run records zero counters even on an
// empty table. A failed pass persists its report too. Both must stay usable.
func TestJobFileRetentionPermitsBackupAndRestart(t *testing.T) {
	for _, tc := range []struct {
		name               string
		dryRun             bool
		wantError          string
		deleted, remaining int64
	}{
		{"empty dry run", true, "", 0, 0},
		{"pruned file", false, "", 1, 0},
		{"failed deletion", false, "job_files_failed", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestoreFixture(t)
			ctx := t.Context()
			db := f.store.DB()
			if !tc.dryRun {
				var id string
				if err := db.QueryRow("SELECT id FROM jobs WHERE project_id=?", f.project).Scan(&id); err != nil {
					t.Fatal(err)
				}
				path := "/api/v1/projects/" + f.project + "/jobs/" + id
				f.request(t, "POST", path+"/files", map[string]any{"caption": "Preview", "data": []byte("<!doctype html><title>Preview</title>")})
				f.request(t, "PATCH", path, map[string]any{"expected_revision": 1, "status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
			}
			if tc.wantError != "" {
				if _, err := db.Exec(`CREATE TRIGGER stop_prune BEFORE DELETE ON job_files BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
					t.Fatal(err)
				}
			}
			cfg := maintenance.Passes(f.store, f.dir, retention.Config{DryRun: tc.dryRun, ReviewHistory: retention.DefaultHistory,
				JobHistory: retention.DefaultHistory, Receipts: retention.DefaultHistory, Diagnostics: retention.DefaultDiagnostics})
			report, skipped, err := retention.RunPass(ctx, f.store, cfg, time.Now().UTC().Add(retention.JobFiles+time.Hour))
			if skipped || (err != nil) != (tc.wantError != "") || report.Error != tc.wantError {
				t.Fatal(report, skipped, err)
			}
			if tc.wantError != "" {
				if _, err := db.Exec("DROP TRIGGER stop_prune"); err != nil {
					t.Fatal(err)
				}
			}
			if n, ok := report.Deleted["job_files"]; n != tc.deleted || (tc.dryRun && !ok) {
				t.Fatal(report)
			}
			var left int64
			if err := db.QueryRow("SELECT count(*) FROM job_files").Scan(&left); err != nil || left != tc.remaining {
				t.Fatalf("remaining files = %d, want %d: %v", left, tc.remaining, err)
			}
			// Check the complete persisted report so a new counter, failure
			// code or top-level field cannot silently diverge from the reader.
			var raw string
			if err := db.QueryRow("SELECT value FROM metadata WHERE key=?", retention.LastPassKey).Scan(&raw); err != nil || !validRetentionReport(raw) {
				t.Fatalf("retention wrote an unreadable report %s: %v", raw, err)
			}
			if _, err := Inspect(ctx, restoreBundle(t, f).Path); err != nil {
				t.Fatal(err)
			}
			if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			if err := ValidateSource(ctx, f.dir); err != nil {
				t.Fatal(err)
			}
			reopened, err := core.Open(ctx, f.dir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if err := StartupGuard(ctx, reopened); err != nil {
				t.Fatal(err)
			}
		})
	}
	if validRetentionReport(`{"started_at":"2026-12-04T10:38:31Z","finished_at":"2026-12-04T10:38:36Z","dry_run":true,"deleted":{"unknown_files":1},"error":""}`) {
		t.Fatal("unknown retention counter accepted")
	}
}

// Writer/validator drift guard (outage 4 Dec 2026): whatever a real
// maintenance pass records must still pass the daemon's startup source
// validation. Run a pass that reports every optional step, then validate the
// live source exactly as startup does.
func TestRetentionPassRecordPassesStartupSourceValidation(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	cfg := retention.Config{Interval: retention.DefaultInterval, ReviewHistory: retention.DefaultHistory, JobHistory: retention.DefaultHistory, Receipts: retention.DefaultHistory, Diagnostics: retention.DefaultDiagnostics,
		Captures: func(context.Context, time.Time) (int64, error) { return 3, nil }}
	report, skipped, err := retention.RunPass(ctx, f.store, cfg, time.Now().UTC())
	if err != nil || skipped || report.Error != "" || report.Deleted["hosted_capture_files"] != 3 {
		t.Fatal(report, skipped, err)
	}
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatal("a recorded maintenance pass made the source invalid for startup", err)
	}
	if err := StartupGuard(ctx, f.store); err != nil {
		t.Fatal("a recorded maintenance pass failed the startup guard", err)
	}
}

// Every clean-up the daemon runs must leave a database the next start accepts.
// Everything in the fixtures is made old, so each clean-up removes real rows.
// The fixtures hold no old checkpoint revisions or source refreshes.
func TestEveryCleanupLeavesADatabaseThatStarts(t *testing.T) {
	longAfter := time.Now().UTC().Add(400 * 24 * time.Hour)
	for name, fixture := range map[string]struct {
		build   func(*testing.T) *restoreFixture
		removes []string
	}{
		"finished review": {func(t *testing.T) *restoreFixture {
			f, _, _ := submittedReviewInventoryFixture(t)
			return f
		}, []string{"hosted_capture_files", "review_snapshots", "inbox_conversations", "inbox_messages", "receipts", "events"}},
		"held selection": {func(t *testing.T) *restoreFixture {
			f, held := selectionInventoryFixture(t, "held")
			// The newest selection of a channel always stays; make this one older.
			for _, statement := range []string{
				`CREATE TEMP TABLE newer AS SELECT * FROM review_selections WHERE id=?1`,
				`UPDATE newer SET id='review_selection_'||lower(hex(randomblob(16))),created_at='` + longAfter.Format(time.RFC3339Nano) + `',updated_at='` + longAfter.Format(time.RFC3339Nano) + `' WHERE id=?1`,
				`INSERT INTO review_selections SELECT * FROM newer WHERE ?1<>''`,
			} {
				if _, err := f.store.DB().Exec(statement, held); err != nil {
					t.Fatal(statement, err)
				}
			}
			return f
		}, []string{"review_selections"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := fixture.build(t)
			ctx := t.Context()
			for _, row := range restoreRows(t, f.store.DB(), `SELECT id FROM inbox_messages`) {
				f.request(t, "POST", "/api/v1/projects/"+f.project+"/messages/"+row[0].(string)+"/ack", map[string]any{})
			}
			cfg := maintenance.Passes(f.store, f.dir, retention.Config{ReviewHistory: retention.DefaultHistory, JobHistory: retention.DefaultHistory, Receipts: retention.DefaultHistory, Diagnostics: retention.DefaultDiagnostics})
			removed := map[string]int64{}
			// The second pass finds what the first one's removals made eligible.
			for pass := range 2 {
				report, skipped, err := retention.RunPass(ctx, f.store, cfg, longAfter.Add(time.Duration(pass)*time.Hour))
				if err != nil || skipped || report.Error != "" {
					t.Fatal(report, skipped, err)
				}
				for table, n := range report.Deleted {
					removed[table] += n
				}
				if err := ValidateSource(ctx, f.dir); err != nil {
					t.Fatal("the next start would refuse this database after removing", report.Deleted, err)
				}
				if err := StartupGuard(ctx, f.store); err != nil {
					t.Fatal("the startup guard refuses this database after removing", report.Deleted, err)
				}
			}
			t.Log("removed", removed)
			for _, table := range fixture.removes {
				if removed[table] == 0 {
					t.Errorf("the fixture proves nothing for %s: %v", table, removed)
				}
			}
		})
	}
}

// A pending online backfill marker is written by a schema step and left in
// place across restarts and backups until the backfill finishes, so it must
// pass the same startup source validation and guard.
func TestPendingBackfillMarkerPassesStartupSourceValidation(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	if _, err := f.store.DB().ExecContext(ctx, core.BackfillPendingSQL("synthetic_backfill")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE metadata SET value='{"cursor":"k0042","rows":42,"batches":3,"started_at":"2026-12-19T10:00:00Z"}' WHERE key=?`, core.BackfillPrefix+"synthetic_backfill"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatal("a pending backfill marker made the source invalid for startup", err)
	}
	if err := StartupGuard(ctx, f.store); err != nil {
		t.Fatal("a pending backfill marker failed the startup guard", err)
	}
}
