package jobs_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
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
		progressOK(t, a.call("PATCH", base+"/"+id, a.admin, "completed-"+id, map[string]any{"expected_revision": 1, "status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}}), 200)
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

// finishTestJob closes a new job as done.
func finishTestJob(t *testing.T, a *testAPI, base, token, id string) {
	t.Helper()
	progressOK(t, a.call("PATCH", base+"/"+id, token, "finish-"+id, map[string]any{"expected_revision": 1, "status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}}), 200)
}

type testResponse struct {
	code int
	body string
}

func TestTypedBlockerFanoutReleasesOnlyReadyDependents(t *testing.T) {
	a := setupAPI(t)
	project := a.createProject("ordinary-fanout", "example/ordinary-fanout")
	worker := a.createWorker(project, "Assignee")
	base := "/api/v1/projects/" + project + "/jobs"
	shared := createBlockedTestJob(t, a, base, "shared", "")
	other := createBlockedTestJob(t, a, base, "other", "")
	first := createBlockedTestJob(t, a, base, "first", worker)
	second := createBlockedTestJob(t, a, base, "second", worker)
	waiting := createBlockedTestJob(t, a, base, "waiting", worker)
	add := func(job, prerequisite string, revision int64) {
		t.Helper()
		progressOK(t, a.call("PATCH", base+"/"+job, a.admin, "wait-"+job+"-"+prerequisite, map[string]any{
			"expected_revision": revision, "add_blocker": jobblocker.Input{Kind: jobblocker.Job, JobID: prerequisite},
		}), 200)
	}
	for _, job := range []string{first, second, waiting} {
		add(job, shared, 1)
	}
	add(waiting, other, 2)
	request := map[string]any{"expected_revision": 1, "status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}}
	progressOK(t, a.call("PATCH", base+"/"+shared, a.admin, "complete-shared", request), 200)
	progressOK(t, a.call("PATCH", base+"/"+shared, a.admin, "complete-shared", request), 200)
	for _, job := range []string{first, second, waiting} {
		var current client.Job
		response := a.call("GET", base+"/"+job, a.admin, "", nil)
		progressOK(t, response, 200)
		decodeResponse(t, response, &current)
		wantStatus, wantRevision, wantBlockers := "active", int64(3), 0
		if job == waiting {
			wantStatus, wantRevision, wantBlockers = "blocked", 4, 1
		}
		if current.Status != wantStatus || current.Revision != wantRevision || len(current.Blockers) != wantBlockers {
			t.Fatalf("unexpected release for %s: %+v", job, current)
		}
	}
	rows, err := a.store.DB().Query(`SELECT resource_id FROM events WHERE project_id=? AND event_type='job.ready' AND revision=3 AND resource_id IN (?, ?) ORDER BY sequence`, project, first, second)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{first, second}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("ready event ordering or deduplication: got %v want %v", got, want)
	}
	var waitingReady int
	if err := a.store.DB().QueryRow(`SELECT count(*) FROM events WHERE project_id=? AND event_type='job.ready' AND resource_id=? AND revision>1`, project, waiting).Scan(&waitingReady); err != nil || waitingReady != 0 {
		t.Fatalf("still-blocked job emitted a ready event: %d %v", waitingReady, err)
	}
}

func TestRetainedBlockersCanBeClearedWithoutIncreasingWriteLimit(t *testing.T) {
	for _, initial := range []int{22, jobblocker.MaxReadableEntries, jobblocker.MaxReadableEntries + 1} {
		t.Run(fmt.Sprint(initial), func(t *testing.T) {
			a := setupAPI(t)
			project := a.createProject("retained", "example/retained")
			base := "/api/v1/projects/" + project + "/jobs"
			id := createBlockedTestJob(t, a, base, "compatibility waits", "")
			path := base + "/" + id
			// Simulate already retained compatibility rows, not newly admitted
			// writes. The ordinary API still limits additions to twenty.
			for i := 0; i < initial; i++ {
				key := fmt.Sprintf("retained-%02d", i)
				if _, err := a.store.DB().Exec(`INSERT INTO job_typed_blockers
					(project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail)
					VALUES(?,?,?,'text','',0,'',0,?)`, project, id, key, "wait "+key); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.store.DB().Exec(`UPDATE jobs SET status='blocked' WHERE project_id=? AND id=?`, project, id); err != nil {
				t.Fatal(err)
			}
			read := func(revision int64, count int) {
				t.Helper()
				r := a.call("GET", path, a.admin, "", nil)
				progressOK(t, r, 200)
				var current client.Job
				decodeResponse(t, r, &current)
				if current.Revision != revision || len(current.Blockers) != count || current.Status != "blocked" {
					t.Fatalf("retained waits: revision=%d count=%d status=%s", current.Revision, len(current.Blockers), current.Status)
				}
			}
			if initial > jobblocker.MaxReadableEntries {
				progressOK(t, a.call("GET", path, a.admin, "", nil), 500)
				return
			}
			read(1, initial)
			refuseAdd := func(rev int64) {
				t.Helper()
				progressOK(t, a.call("PATCH", path, a.admin, fmt.Sprintf("add-refused-%d", rev),
					map[string]any{"expected_revision": rev, "add_blocker": jobblocker.Input{Kind: jobblocker.Text, Text: "one additional wait"}}), 400)
			}
			refuseAdd(1)
			for i := 0; i < 2; i++ {
				rev := int64(i + 1)
				key := fmt.Sprintf("retained-%02d", i)
				clear := map[string]any{"expected_revision": rev, "clear_blocker": jobblocker.Clear{ID: key, Reason: "Confirmed resolved"}}
				progressOK(t, a.call("PATCH", path, a.admin, "clear-"+key, clear), 200)
				progressOK(t, a.call("PATCH", path, a.admin, "clear-"+key, clear), 200)
				read(rev+1, initial-i-1)
				refuseAdd(rev + 1)
				var entry client.JobHistoryEntry
				history := a.call("GET", fmt.Sprintf("%s/history/%d", path, rev+1), a.admin, "", nil)
				progressOK(t, history, 200)
				decodeResponse(t, history, &entry)
				if entry.State.ClearedBlocker == nil || entry.State.ClearedBlocker.Blocker.ID != key {
					t.Fatalf("recovery history missing cleared wait: %+v", entry.State.ClearedBlocker)
				}
			}
		})
	}
}
