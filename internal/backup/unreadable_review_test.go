package backup

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func reportUnreadable(t *testing.T, s *core.Store, project string, pull int64, at time.Time) {
	t.Helper()
	stamp := at.UTC().Format(time.RFC3339Nano)
	if _, err := s.DB().Exec(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at) VALUES(?,'controller_fault',?,'warning','open',?,?,1,'Synthetic damage.','','','',0,'','','')`, core.NewID("health_issue"), "review_record_unreadable/"+project+"/"+strconv.FormatInt(pull, 10), stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

// Every saved review record in the fixture is damaged in turn. Whatever the
// checks refuse as undiscovered damage must pass once its PR is reported.
func TestBackupPassesOnlyReportedUnreadableReviews(t *testing.T) {
	f := comparisonInventoryFixture(t, false)
	db := f.store.DB()
	rows, err := db.Query(`SELECT m.name,p.name FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type='table' AND m.name LIKE 'review\_%' ESCAPE '\' AND p.name LIKE '%\_json' ESCAPE '\' ORDER BY 1,2`)
	if err != nil {
		t.Fatal(err)
	}
	var columns [][2]string
	for rows.Next() {
		var c [2]string
		if err := rows.Scan(&c[0], &c[1]); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var pulls []int64
	numbers, err := db.Query(`SELECT DISTINCT pull_number FROM review_operations WHERE project_id=?`, f.project)
	if err != nil {
		t.Fatal(err)
	}
	for numbers.Next() {
		var n int64
		if err := numbers.Scan(&n); err != nil {
			t.Fatal(err)
		}
		pulls = append(pulls, n)
	}
	if err := numbers.Close(); err != nil {
		t.Fatal(err)
	}
	refused := map[string]bool{}
	for _, c := range columns {
		table, column := c[0], c[1]
		var id int64
		var saved string
		// These hold what GitHub showed, not review records. Nothing reports them
		// as unreadable, so their damage still fails the backup.
		if slices.Contains([]string{"review_finding_versions", "review_pull_versions", "review_run_versions"}, table) {
			continue
		}
		if db.QueryRow(`SELECT rowid,`+column+` FROM `+table+` WHERE `+column+`<>'' ORDER BY rowid LIMIT 1`).Scan(&id, &saved) != nil {
			continue
		}
		damage := func(body string) error {
			_, err := db.Exec(`UPDATE `+table+` SET `+column+`=? WHERE rowid=?`, body, id)
			return err
		}
		// An indexed or checked column takes only JSON, but not only its own.
		err := damage(`{`)
		if err != nil {
			err = damage(`{}`)
		}
		if err != nil {
			t.Logf("%s.%s cannot be damaged here: %v", table, column, err)
			continue
		}
		name := table + "." + column
		_, err = Create(t.Context(), f.store, f.dir, filepath.Join(t.TempDir(), "unreported"))
		if err != nil {
			var failure *core.Error
			if !errors.As(err, &failure) || failure.Code != "backup_invalid" {
				t.Fatal(name, err)
			}
			refused[name] = true
			reportUnreadable(t, f.store, f.project, 0, time.Now())
			for _, n := range pulls {
				reportUnreadable(t, f.store, f.project, n, time.Now())
			}
			if s, err := Create(t.Context(), f.store, f.dir, filepath.Join(t.TempDir(), "reported")); err != nil {
				t.Errorf("%s: a reported record still fails the backup: %v", name, err)
			} else if !strings.Contains(s.UnreadableReviews, f.project+"/"+strconv.FormatInt(pulls[0], 10)) {
				t.Errorf("%s: backup did not name the PR: %q", name, s.UnreadableReviews)
			}
			if _, err := db.Exec(`DELETE FROM instance_health_issues`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`UPDATE `+table+` SET `+column+`=? WHERE rowid=?`, saved, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Log("records the checks read:", refused)
	if !refused["review_execution_evidence.body_json"] {
		t.Fatal("undiscovered evidence damage passed the backup")
	}
}

func TestRestoreListsReportedUnreadableReviews(t *testing.T) {
	f := comparisonInventoryFixture(t, true)
	db := f.store.DB()
	var pull int64
	if err := db.QueryRow(`SELECT o.pull_number FROM review_execution_evidence e JOIN review_operations o ON o.id=e.operation_id WHERE o.channel='cli'`).Scan(&pull); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE review_execution_evidence SET body_json='{}' WHERE operation_id IN (SELECT id FROM review_operations WHERE channel='cli')`); err != nil {
		t.Fatal(err)
	}
	reportUnreadable(t, f.store, f.project, pull+1, time.Now())
	_, err := Create(t.Context(), f.store, f.dir, filepath.Join(t.TempDir(), "other"))
	backupCode(t, err, "backup_invalid") // Another PR's report covers nothing here.
	reportUnreadable(t, f.store, f.project, pull, time.Now())
	want := f.project + "/" + strconv.FormatInt(pull, 10)
	bundle := restoreBundle(t, f)
	inspected, err := Inspect(t.Context(), bundle.Path)
	if err != nil || !strings.Contains(inspected.UnreadableReviews, want) || inspected.UnreadableReviews != bundle.UnreadableReviews {
		t.Fatal("inspection does not list the unreadable review", inspected, err)
	}
	restored, err := Restore(t.Context(), bundle.Path, filepath.Join(t.TempDir(), "restored"))
	if err != nil || restored.UnreadableReviews != bundle.UnreadableReviews {
		t.Fatal("restore does not list the unreadable review", restored, err)
	}
}

func TestUnreadableReviewsFitTheSummary(t *testing.T) {
	f := newRestoreFixture(t)
	for n := int64(1); n <= 13; n++ {
		reportUnreadable(t, f.store, f.project, n, time.Now())
	}
	bundle := restoreBundle(t, f)
	if !strings.HasSuffix(bundle.UnreadableReviews, "and 3 more") {
		t.Fatal(bundle.UnreadableReviews)
	}
	short, err := unreadableReviews(t.Context(), bundle.Path, func(list string) bool { return len(list) < 80 })
	if err != nil || !strings.HasSuffix(short, "more") || len(short) >= 80 {
		t.Fatal(short, err)
	}
	if none, err := unreadableReviews(t.Context(), bundle.Path, func(string) bool { return false }); err != nil || none != "13" {
		t.Fatal(none, err)
	}
}

func TestRetentionKeepsNewestBackupFromBeforeTheDamage(t *testing.T) {
	f, m := newManagedFixture(t, 4)
	if reports := runManaged(t, m, 4); len(reports) != 0 {
		t.Fatal(reports)
	}
	bundles := retainedIntegrityBundles(t, m) // Newest first.
	var created string
	if err := f.store.DB().QueryRow(`SELECT created_at FROM managed_backup_bundles WHERE id=?`, bundles[1].id).Scan(&created); err != nil {
		t.Fatal(err)
	}
	damaged, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		t.Fatal(err)
	}
	reportUnreadable(t, f.store, f.project, 1, damaged)
	m.config.Keep = 1
	if err := m.retain(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"retained", "deleted", "retained", "deleted"} {
		if got := retentionBundleState(t, m, bundles[i]); got != want {
			t.Errorf("bundle %d is %s, want %s", i, got, want)
		}
	}
	if _, err := f.store.DB().Exec(`UPDATE instance_health_issues SET state='resolved',resolved_at=last_seen_at`); err != nil {
		t.Fatal(err)
	}
	if err := m.retain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := retentionBundleState(t, m, bundles[2]); got != "deleted" {
		t.Fatal("the extra copy outlived the damage:", got)
	}
}
