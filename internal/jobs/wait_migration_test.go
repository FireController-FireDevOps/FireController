package jobs_test

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestTypedBlockerMigrationConvertsLiveWaitsOnce(t *testing.T) {
	a := setupAPI(t)
	project := a.createProject("convert-waits", "example/convert-waits")
	base := "/api/v1/projects/" + project + "/jobs"
	open := createBlockedTestJob(t, a, base, "Open prerequisite", "")
	done := createBlockedTestJob(t, a, base, "Completed prerequisite", "")
	dependent := createBlockedTestJob(t, a, base, "Dependent job", "")
	progressOK(t, a.call("PATCH", base+"/"+done, a.admin, "complete", map[string]any{"expected_revision": 1, "status": "completed"}), 200)
	for _, statement := range []string{
		`DROP TABLE job_typed_blockers`,
		`DROP TABLE job_wait_clocks`,
		`DROP TABLE worker_startup_receipts`,
		`CREATE TABLE job_blockers(project_id TEXT,job_id TEXT,blocker_job_id TEXT)`,
		`UPDATE metadata SET value='14' WHERE key='schema:jobs'`,
	} {
		if _, err := a.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{open, done} {
		if _, err := a.store.DB().Exec(`INSERT INTO job_blockers VALUES(?,?,?)`, project, dependent, target); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.store.DB().Exec(`UPDATE job_progress SET blocker='Wait for support' WHERE project_id=? AND job_id=?`, project, dependent); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := jobs.EnsureSchema(t.Context(), a.store); err != nil {
			t.Fatal(err)
		}
	}
	match, err := core.MatchesBaselineSchema(t.Context(), a.store.DB())
	if err != nil || !match {
		t.Fatalf("migrated schema differs from baseline: %v", err)
	}
	var current client.Job
	res := a.call("GET", base+"/"+dependent, a.admin, "", nil)
	progressOK(t, res, 200)
	decodeResponse(t, res, &current)
	if current.Status != "blocked" || current.Revision != 2 || len(current.Blockers) != 2 || current.Progress.Blocker != "" {
		t.Fatalf("incorrect converted state: %+v", current)
	}
	for _, blocker := range current.Blockers {
		if blocker.JobID != open && blocker.Text != "Wait for support" {
			t.Fatalf("unexpected blocker after conversion: %+v", blocker)
		}
	}
	history := a.call("GET", base+"/"+dependent+"/history/2", a.admin, "", nil)
	if history.Code != 200 || !strings.Contains(history.Body.String(), "Wait for support") {
		t.Fatal("migration failed to record history", history.Body.String())
	}
}
