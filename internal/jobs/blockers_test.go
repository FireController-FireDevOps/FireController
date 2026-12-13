package jobs_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestJobBlockersBlockAndReleaseOnCompletion(t *testing.T) {
	a := setupAPI(t)
	project := a.createProject("deps", "example/deps")
	worker := a.createWorker(project, "Assignee")
	base := "/api/v1/projects/" + project + "/jobs"
	prerequisite := createBlockedTestJob(t, a, base, "prerequisite", "")
	other := createBlockedTestJob(t, a, base, "other", "")
	dependent := createBlockedTestJob(t, a, base, "dependent", worker)
	add := func(key, job string, revision int64, in jobblocker.Input, want int) {
		t.Helper()
		progressOK(t, a.call("PATCH", base+"/"+job, a.admin, key, map[string]any{"expected_revision": revision, "add_blocker": in}), want)
	}
	add("block-first", dependent, 1, jobblocker.Input{Kind: jobblocker.Job, JobID: prerequisite}, 200)
	add("block-second", dependent, 2, jobblocker.Input{Kind: jobblocker.Job, JobID: other}, 200)
	for _, input := range []struct {
		name, subject, target string
		revision              int64
	}{
		{"self", dependent, dependent, 3}, {"cycle", prerequisite, dependent, 1}, {"missing", dependent, "job_missing", 3}, {"duplicate", dependent, other, 3},
	} {
		add(input.name, input.subject, input.revision, jobblocker.Input{Kind: jobblocker.Job, JobID: input.target}, 400)
	}
	finish := func(id string) {
		t.Helper()
		progressOK(t, a.call("PATCH", base+"/"+id, a.admin, "completed-"+id, map[string]any{"expected_revision": 1, "status": "completed"}), 200)
	}
	assert := func(revision int64, status string, blockers, notices int) {
		t.Helper()
		var job client.Job
		decodeResponse(t, a.call("GET", base+"/"+dependent, a.admin, "", nil), &job)
		if job.Revision != revision || job.Status != status || len(job.Blockers) != blockers {
			t.Fatalf("unexpected job after clear: %+v", job)
		}
		var count int
		err := a.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND body LIKE ?`, project, worker, "%"+dependent+" is ready.%").Scan(&count)
		if err != nil || count != notices {
			t.Fatalf("notices = %d, expected %d: %v", count, notices, err)
		}
	}
	assert(3, "blocked", 2, 0)
	finish(prerequisite)
	assert(4, "blocked", 1, 0)
	finish(other)
	finish(other) // exact replay cannot send again
	assert(5, "active", 0, 1)
	for rev, id := range map[string]string{"4": prerequisite, "5": other} {
		var entry client.JobHistoryEntry
		decodeResponse(t, a.call("GET", base+"/"+dependent+"/history/"+rev, a.admin, "", nil), &entry)
		got := entry.State.ClearedBlocker
		if got == nil || got.Blocker.JobID != id || got.Outcome != "job_completed" {
			t.Fatalf("revision %s has no attributable clear: %+v", rev, got)
		}
	}
}

func TestPullBlockersFollowVerifiedPRFacts(t *testing.T) {
	a := setupAPI(t)
	project := a.createProject("pull-waits", "example/pull-waits")
	worker := a.createWorker(project, "Assignee")
	if _, err := a.store.DB().Exec(`UPDATE projects SET github_repository_id=73 WHERE id=?`, project); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + project + "/jobs"
	job := createBlockedTestJob(t, a, base, "PR waiting", worker)
	for i, kind := range []string{jobblocker.PRMerged, jobblocker.CI} {
		progressOK(t, a.call("PATCH", base+"/"+job, a.admin, "add-"+kind, map[string]any{"expected_revision": i + 1, "add_blocker": jobblocker.Input{Kind: kind, PullNumber: 19}}), 200)
	}
	observe := jobs.ObservePullBlockers(nil)
	proof := func(repository, pull int64, state, ci string) {
		t.Helper()
		if err := a.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			return observe(ctx, tx, project, repository, pull, state, ci)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var current client.Job
	read := func() {
		t.Helper()
		decodeResponse(t, a.call("GET", base+"/"+job, a.admin, "", nil), &current)
	}
	proof(74, 19, "merged", "test proof from the wrong repository")
	proof(73, 20, "merged", "test proof from the wrong PR")
	proof(73, 19, "open", "")
	read()
	if len(current.Blockers) != 2 || current.Revision != 3 {
		t.Fatal("unrelated or unproven observation cleared a blocker", current.Blockers)
	}
	proof(73, 19, "open", "gate main head abc base def checked ghi")
	read()
	if len(current.Blockers) != 1 || current.Blockers[0].Kind != jobblocker.PRMerged || current.Revision != 4 {
		t.Fatal("CI proof cleared the wrong blockers", current.Blockers)
	}
	proof(73, 19, "closed", "")
	read()
	if len(current.Blockers) != 1 || current.Revision != 4 {
		t.Fatal("closed but unmerged PR cleared a merge blocker", current.Blockers)
	}
	proof(73, 19, "merged", "")
	read()
	if len(current.Blockers) != 0 || current.Status != "active" || current.Revision != 5 {
		t.Fatal("authoritative merge did not release the job", current)
	}
	var entry client.JobHistoryEntry
	decodeResponse(t, a.call("GET", base+"/"+job+"/history/4", a.admin, "", nil), &entry)
	if entry.State.ClearedBlocker == nil || !strings.Contains(entry.State.ClearedBlocker.Evidence, "head abc") {
		t.Fatal("required CI proof was not retained", entry)
	}
}

func createBlockedTestJob(t *testing.T, a *testAPI, base, title, worker string) string {
	t.Helper()
	r := a.call(http.MethodPost, base, a.admin, "create-"+title, map[string]any{"title": title, "worker_id": worker})
	progressOK(t, r, http.StatusCreated)
	var out receipt
	decodeResponse(t, r, &out)
	return out.ID
}

type testResponse struct {
	code int
	body string
}
