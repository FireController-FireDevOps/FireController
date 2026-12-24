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
	progressOK(t, a.call("PATCH", base+"/"+done, a.admin, "complete", map[string]any{"expected_revision": 1, "status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}}), 200)
	questionTables := []string{
		`DROP TABLE job_finish`, `DROP TABLE job_log`, `DROP TABLE job_change_entries`,
		`DROP TABLE question_pushes`, `DROP TABLE user_devices`,
		`DROP TABLE job_question_replies`, `DROP TABLE job_questions`,
		`DROP TABLE job_requesters`, `DROP TABLE user_logins`, `DROP TABLE users`,
	}
	for _, statement := range append([]string{
		`DROP TABLE job_typed_blockers`,
		`DROP TABLE job_wait_clocks`,
		`DROP TABLE worker_startup_receipts`,
		`CREATE TABLE job_blockers(project_id TEXT,job_id TEXT,blocker_job_id TEXT)`,
		`UPDATE metadata SET value='14' WHERE key='schema:jobs'`,
	}, questionTables...) {
		if _, err := a.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	dropStartedColumns := func() {
		t.Helper()
		for _, column := range []string{"started_model", "started_effort"} {
			if _, err := a.store.DB().Exec(`ALTER TABLE worker_launches DROP COLUMN ` + column); err != nil {
				t.Fatal(err)
			}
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
	if _, err := a.store.DB().Exec(`INSERT INTO job_progress_history
		(id,project_id,job_id,job_revision,actor_id,worker_id,summary,next,blocker,evidence_json,created_at)
		SELECT 'job_progress_original',p.project_id,p.job_id,p.job_revision,'original-actor','',
		       p.summary,p.next,p.blocker,p.evidence_json,j.updated_at
		FROM job_progress p JOIN jobs j ON j.project_id=p.project_id AND j.id=p.job_id
		WHERE p.project_id=? AND p.job_id=?`, project, dependent); err != nil {
		t.Fatal(err)
	}
	if err := progressSnapshot(t, a); err != nil {
		t.Fatal("v14 current progress and archive must agree before conversion", err)
	}
	dropStartedColumns()
	for range 2 {
		if err := jobs.EnsureSchema(t.Context(), a.store); err != nil {
			t.Fatal(err)
		}
	}
	if err := progressSnapshot(t, a); err != nil {
		t.Fatal("typed blocker conversion left invalid backup progress", err)
	}
	// Reproduce the deployed v15 state by removing only the v16 repair entry.
	// All rows written by the typed-blocker conversion remain in place.
	if _, err := a.store.DB().Exec(`DELETE FROM job_progress_history WHERE project_id=? AND job_id=? AND actor_id='service-job-schema'`, project, dependent); err != nil {
		t.Fatal(err)
	}
	for _, statement := range append([]string{`UPDATE metadata SET value='15' WHERE key='schema:jobs'`}, questionTables...) {
		if _, err := a.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := progressSnapshot(t, a); err == nil {
		t.Fatal("v15 mismatch was accepted by the backup validator")
	}
	dropStartedColumns()
	for range 2 {
		if err := jobs.EnsureSchema(t.Context(), a.store); err != nil {
			t.Fatal(err)
		}
	}
	if err := progressSnapshot(t, a); err != nil {
		t.Fatal("v15 repair left invalid backup progress", err)
	}
	var entries, originals int
	err := a.store.DB().QueryRow(`SELECT count(*), sum(id='job_progress_original' AND blocker='Wait for support')
		FROM job_progress_history WHERE project_id=? AND job_id=?`, project, dependent).Scan(&entries, &originals)
	if err != nil || entries != 2 || originals != 1 {
		t.Fatalf("repair did not append exactly one entry and preserve the original: entries=%d originals=%d err=%v", entries, originals, err)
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

// Only active jobs had a running clock, so an upgraded stopped job takes its
// last change, and its history says that older status changes are missing.
func TestJobFinishUpgradeDatesStoppedJobs(t *testing.T) {
	a := setupAPI(t)
	project := a.createProject("date-stopped", "example/date-stopped")
	base := "/api/v1/projects/" + project + "/jobs"
	parked := createBlockedTestJob(t, a, base, "Parked", "")
	active := createBlockedTestJob(t, a, base, "Active", "")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	progressOK(t, a.call("PATCH", base+"/"+parked, a.admin, "park", map[string]any{"expected_revision": 1, "status": "parked"}), 200)
	exec(`UPDATE jobs SET created_at='2026-12-01T00:00:00Z',updated_at='2026-12-20T00:00:00Z'`)
	exec(`INSERT OR REPLACE INTO job_wait_clocks(project_id,job_id,quiet_since_unix) VALUES(?,?,5),(?,?,5)`, project, parked, project, active)
	exec(`DROP TABLE job_finish`)
	exec(`DROP TABLE job_change_entries`)
	exec(`DROP TABLE job_log`)
	exec(`DROP TABLE job_requesters`)
	exec(core.JobQuestionsStep[2])
	exec(`UPDATE metadata SET value='19' WHERE key='schema:jobs'`)
	if err := jobs.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), a.store.DB()); err != nil || !match {
		t.Fatalf("migrated schema differs from baseline: %v", err)
	}
	for job, want := range map[string]int64{parked: 1797724800, active: 5} {
		var moved int64
		if err := a.store.DB().QueryRow(`SELECT quiet_since_unix FROM job_wait_clocks WHERE job_id=?`, job).Scan(&moved); err != nil || moved != want {
			t.Fatalf("clock = %d, want %d: %v", moved, want, err)
		}
	}
	created := func(job string) string {
		t.Helper()
		res := a.call("GET", base+"/"+job+"/log", a.admin, "", nil)
		progressOK(t, res, 200)
		var page struct {
			Items []struct{ Kind, Detail string }
		}
		decodeResponse(t, res, &page)
		last := page.Items[len(page.Items)-1]
		if last.Kind != "created" {
			t.Fatalf("history doesn't end with the job's creation: %+v", page.Items)
		}
		return last.Detail
	}
	if created(parked) == "" {
		t.Fatal("an upgraded job doesn't say that older status changes are missing")
	}
	exec(`UPDATE jobs SET created_at='2027-06-01T00:00:00Z' WHERE id=?`, active)
	if created(active) != "" {
		t.Fatal("a job from after the upgrade says its history is incomplete")
	}
}
