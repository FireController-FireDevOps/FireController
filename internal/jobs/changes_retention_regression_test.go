package jobs_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/retention"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestChangesRetentionDurableDateAndWithdrawal(t *testing.T) {
	for _, mode := range []string{"date", "date-in-window", "withdrawal"} {
		t.Run(mode, func(t *testing.T) {
			a, project, token, worker, path := progressFixture(t)
			job := strings.TrimPrefix(path, "/api/v1/projects/"+project+"/jobs/")
			var revision int64
			write := func(title, body string) {
				t.Helper()
				r := a.callWorker("PUT", path+"/summary", token, worker, fmt.Sprintf("durable-%d", revision), map[string]any{"expected_job_revision": 1, "expected_revision": revision, "title": title, "body": body})
				progressOK(t, r, 200)
				revision++
			}
			write("Withdrawn A", "old A")
			if mode == "withdrawal" {
				write("", "")
			} else {
				write("Old B", "original B")
			}
			for i := 0; i < 20; i++ {
				write(fmt.Sprintf("Filler %02d", i), "filler body")
			}
			now := time.Now().UTC()
			age := 48 * time.Hour
			if mode == "date" {
				age = 40 * 24 * time.Hour
			}
			old := now.Add(-age).Format(time.RFC3339Nano)
			for _, table := range []string{"job_summary_history", "job_summaries"} {
				if _, err := a.store.DB().Exec("UPDATE "+table+" SET created_at=? WHERE project_id=? AND job_id=?", old, project, job); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.store.DB().Exec("UPDATE job_change_entries SET original_at=? WHERE project_id=? AND job_id=?", old, project, job); err != nil {
				t.Fatal(err)
			}
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			// TempDir inherits the umask. A lease refuses group-writable parents.
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			lease := filepath.Join(dir, "phase.lock")
			if err := os.WriteFile(lease, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := reviews.EnsureSchema(t.Context(), a.store); err != nil {
				t.Fatal(err)
			}
			if _, err := a.store.DB().Exec("DROP TABLE IF EXISTS review_selection_decision_history; CREATE TABLE review_selection_decision_history(sequence INTEGER PRIMARY KEY,last_seen_at TEXT NOT NULL)"); err != nil {
				t.Fatal(err)
			}
			cfg := retention.Config{PhaseLease: lease, ReviewHistory: 365 * 24 * time.Hour, JobHistory: 24 * time.Hour, Diagnostics: 365 * 24 * time.Hour}
			report, skip, err := retention.RunPass(t.Context(), a.store, cfg, now)
			if skip || err != nil || report.Deleted["job_summary_history"] < 1 {
				t.Fatalf("actual retention: %+v skip=%v err=%v", report, skip, err)
			}
			var retained int
			if err := a.store.DB().QueryRow("SELECT count(*) FROM job_summary_history WHERE project_id=? AND job_id=? AND revision=2", project, job).Scan(&retained); err != nil || retained != 0 {
				t.Fatalf("first title/clear must actually prune: %d %v", retained, err)
			}
			if mode != "withdrawal" {
				write("Old B", "corrected B")
			}
			r := a.call("GET", "/api/v1/projects/"+project+"/changes?days=30", token, "", nil)
			progressOK(t, r, 200)
			var out jobs.Changes
			decodeResponse(t, r, &out)
			foundOriginal := false
			for _, item := range out.Items {
				if mode == "withdrawal" && item.Title == "Withdrawn A" {
					t.Errorf("actual retention resurrected withdrawn title: %+v", item)
				}
				if mode == "date" && item.Title == "Old B" {
					t.Errorf("actual retention redated correction: %+v", item)
				}
				if mode == "date-in-window" && item.Title == "Old B" {
					foundOriginal = true
					if item.At != old || item.Body != "corrected B" || item.AtIsLatestPossibleStart {
						t.Errorf("actual retention lost exact original date or latest body: %+v", item)
					}
				}
			}
			if mode == "date-in-window" && !foundOriginal {
				t.Fatal("actual retention lost active in-window correction")
			}
			if mode == "withdrawal" {
				write("Withdrawn A", "new after clear")
				r := a.call("GET", "/api/v1/projects/"+project+"/changes?days=30", token, "", nil)
				progressOK(t, r, 200)
				decodeResponse(t, r, &out)
				for _, item := range out.Items {
					if item.Title == "Withdrawn A" {
						if item.At == old || item.Body != "new after clear" || item.AtIsLatestPossibleStart {
							t.Errorf("clear/re-add did not create exact new entry: %+v", item)
						}
						return
					}
				}
				t.Fatal("clear/re-add missing after actual retention")
			}
		})
	}
}

func TestChangesUnknownDatePersistsUntilClearAndRestart(t *testing.T) {
	a, project, token, worker, path := progressFixture(t)
	job := strings.TrimPrefix(path, "/api/v1/projects/"+project+"/jobs/")
	now := time.Now().UTC().Truncate(time.Second)
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	// Actual authored history with a lost clear: revision 1 is no longer
	// known active, revision 3 is the oldest proof of the repeated title.
	for i, row := range []struct{ title, body, at string }{
		{"Withdrawn", "old", at(-72 * time.Hour)},
		{"", "", at(-48 * time.Hour)},
		{"Same title", "first retained", at(-2 * time.Hour)},
		{"Same title", "corrected", at(-time.Hour)},
	} {
		r := a.callWorker("PUT", path+"/summary", token, worker, fmt.Sprintf("upgrade-%d", i), map[string]any{"expected_job_revision": 1, "expected_revision": i, "title": row.title, "body": row.body})
		progressOK(t, r, 200)
		if _, err := a.store.DB().Exec("UPDATE job_summary_history SET created_at=? WHERE project_id=? AND job_id=? AND revision=?", row.at, project, job, i+1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.store.DB().Exec("DELETE FROM job_summary_history WHERE project_id=? AND job_id=? AND revision=2", project, job); err != nil {
		t.Fatal(err)
	}
	// The note's date is only the latest it can be.
	if _, err := a.store.DB().Exec("UPDATE job_change_entries SET original_at=?,at_is_latest_possible_start=1 WHERE project_id=? AND job_id=?", at(-2*time.Hour), project, job); err != nil {
		t.Fatal(err)
	}
	read := func() []jobs.Change {
		t.Helper()
		r := a.call("GET", "/api/v1/projects/"+project+"/changes?days=30", token, "", nil)
		progressOK(t, r, 200)
		var out jobs.Changes
		decodeResponse(t, r, &out)
		return out.Items
	}
	check := func(title, body, date string, uncertain bool) {
		t.Helper()
		for _, item := range read() {
			if item.Title == title {
				if item.Body != body || date != "" && item.At != date || item.AtIsLatestPossibleStart != uncertain {
					t.Fatalf("change = %+v", item)
				}
				return
			}
		}
		t.Fatalf("missing %q", title)
	}
	if items := read(); len(items) != 1 {
		t.Fatalf("uncertain epoch revived withdrawn content: %+v", items)
	}
	check("Same title", "corrected", at(-2*time.Hour), true)
	write := func(rev int, key, title, body string) {
		t.Helper()
		progressOK(t, a.callWorker("PUT", path+"/summary", token, worker, key, map[string]any{"expected_job_revision": 1, "expected_revision": rev, "title": title, "body": body}), 200)
	}
	write(4, "correction", "Same title", "after migration")
	check("Same title", "after migration", at(-2*time.Hour), true)
	write(5, "unseen", "Unseen title", "new spelling")
	check("Unseen title", "new spelling", "", true)
	var dbFile string
	if err := a.store.DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&dbFile); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := core.Open(t.Context(), filepath.Dir(dbFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	if err = jobs.EnsureSchema(t.Context(), reopened); err != nil {
		t.Fatal(err)
	}
	a.store = reopened
	a.mux = http.NewServeMux()
	a.mux.Handle("/", server.New(reopened))
	jobs.Register(a.mux, reopened)
	check("Same title", "after migration", at(-2*time.Hour), true)
	write(6, "clear", "", "")
	if items := read(); len(items) != 0 {
		t.Fatalf("clear did not withdraw: %+v", items)
	}
	// Exact replay of an earlier accepted write recovers its receipt and
	// cannot resurrect a withdrawn change.
	write(4, "correction", "Same title", "after migration")
	if items := read(); len(items) != 0 {
		t.Fatalf("replay resurrected: %+v", items)
	}
	write(7, "revive", "Same title", "new after explicit clear")
	check("Same title", "new after explicit clear", "", false)
	write(8, "next-known", "Another known title", "new known date")
	check("Another known title", "new known date", "", false)
	write(9, "known-correction", "Same title", "corrected after clear")
	check("Same title", "corrected after clear", "", false)
	check("Another known title", "new known date", "", false)
}
