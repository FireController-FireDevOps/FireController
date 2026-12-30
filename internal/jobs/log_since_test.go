package jobs_test

import (
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// The upgrade that added job_log recorded when, so a job from before it says
// that older status changes are missing.
func TestJobFromBeforeTheLogSaysItsHistoryIsIncomplete(t *testing.T) {
	a := setupAPI(t)
	project := a.createProject("before-log", "example/before-log")
	base := "/api/v1/projects/" + project + "/jobs"
	older := createBlockedTestJob(t, a, base, "Older", "")
	newer := createBlockedTestJob(t, a, base, "Newer", "")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE jobs SET created_at='2026-12-01T00:00:00Z'`)
	exec(`INSERT INTO metadata(key,value) VALUES(?,'2026-12-20T00:00:00.000Z')`, core.JobLogSinceKey)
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
	if created(older) == "" {
		t.Fatal("an older job doesn't say that older status changes are missing")
	}
	exec(`UPDATE jobs SET created_at='2027-06-01T00:00:00Z' WHERE id=?`, newer)
	if created(newer) != "" {
		t.Fatal("a job from after the upgrade says its history is incomplete")
	}
}
