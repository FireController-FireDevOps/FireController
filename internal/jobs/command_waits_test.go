package jobs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

type commandWaitFixture struct {
	*testing.T
	a                          *testAPI
	base, worker, other, admin string
}

func newCommandWaitFixture(t *testing.T) commandWaitFixture {
	t.Helper()
	a, project, writer, worker, other, _, _ := primaryFixture(t)
	f := commandWaitFixture{T: t, a: a, base: "/api/v1/projects/" + project, worker: worker, other: other, admin: a.admin}
	manager := "command-wait-helper"
	hash := sha256.Sum256([]byte(manager))
	progressOK(t, a.call("POST", f.base+"/credentials", a.admin, "helper-login", map[string]any{"token_sha256": hex.EncodeToString(hash[:]), "permissions": []string{"read", "write", "manage"}}), 200)
	f.admin = manager
	progressOK(t, a.callWorker("PUT", f.base+"/workers/"+worker+"/wake-location", writer, worker, "claim-chat",
		map[string]any{"kind": "codex", "host": "Workshop", "target": "01a1fb81-dc7a-7f33-bdee-000000000001"}), 200)
	return f
}

func (f commandWaitFixture) job(id string) client.Job {
	f.Helper()
	var job client.Job
	decodeResponse(f.T, f.a.call("GET", f.base+"/jobs/"+id, f.a.admin, "", nil), &job)
	return job
}

func (f commandWaitFixture) wait(job, command string, status int) {
	f.Helper()
	revision := f.job(job).Revision
	progressOK(f.T, f.a.call("PATCH", f.base+"/jobs/"+job, f.a.admin, fmt.Sprint("wait-", job, command, revision), map[string]any{"expected_revision": revision,
		"add_blocker": map[string]any{"kind": "command", "command_id": command, "wait_seconds": 3600, "text": "Full test run"}}), status)
}

func (f commandWaitFixture) waits(host string) []client.CommandWait {
	f.Helper()
	response := f.a.call("GET", f.base+"/wake/commands?host="+host, f.admin, "", nil)
	progressOK(f.T, response, 200)
	if strings.Contains(response.Body.String(), "Full test run") {
		f.Fatal("the helper's list must not carry the job's words")
	}
	var page client.CommandWaitPage
	decodeResponse(f.T, response, &page)
	return page.Items
}

func (f commandWaitFixture) ended(key, host, blocker string, exit any) string {
	f.Helper()
	body := map[string]any{"host": host}
	if exit != nil {
		body["exit_status"] = exit
	}
	response := f.a.call("POST", f.base+"/wake/commands/"+blocker+"/ended", f.admin, key, body)
	progressOK(f.T, response, 200)
	var value receipt
	decodeResponse(f.T, response, &value)
	return value.Outcome
}

func (f commandWaitFixture) messages(like string) int {
	f.Helper()
	var count int
	if err := f.a.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND body LIKE ?`, f.worker, "%"+like+"%").Scan(&count); err != nil {
		f.Fatal(err)
	}
	return count
}

func TestCommandWaitWakesItsWorkerWithTheResult(t *testing.T) {
	f := newCommandWaitFixture(t)
	list := f.base + "/jobs"
	job := createBlockedTestJob(t, f.a, list, "Prove the change", f.worker)
	f.wait(job, "1223-run", 200)
	f.wait(job, "1223-run", 400) // the same command is already waited for
	current := f.job(job)
	if current.Status != "blocked" || len(current.Blockers) != 1 || current.Blockers[0].Host != "workshop" || current.Blockers[0].Until == "" {
		t.Fatalf("the wait must show where and until when: %+v", current)
	}
	blocker := current.Blockers[0].ID
	if got := f.waits("Workshop"); len(got) != 1 || got[0] != (client.CommandWait{BlockerID: blocker, CommandID: "1223-run"}) {
		t.Fatalf("waits = %+v", got)
	}
	if got := f.waits("elsewhere"); len(got) != 0 {
		t.Fatalf("another machine sees %+v", got)
	}
	if outcome := f.ended("wrong-host", "elsewhere", blocker, 0); outcome != "unchanged" {
		t.Fatal("another machine ended the wait")
	}
	if outcome := f.ended("end", "workshop", blocker, 75); outcome != "updated" {
		t.Fatal(outcome)
	}
	if outcome := f.ended("end-again", "workshop", blocker, 75); outcome != "unchanged" {
		t.Fatal("a repeated report changed something")
	}
	if current = f.job(job); current.Status != "active" || len(current.Blockers) != 0 || f.messages("ended with exit status 75 (Full test run)") != 1 {
		t.Fatalf("job %+v, messages %d", current, f.messages("ended with exit status"))
	}
}

// A result is delivered even while the job still waits for something else.
func TestCommandWaitReportsBesideOtherWaits(t *testing.T) {
	f := newCommandWaitFixture(t)
	job := createBlockedTestJob(t, f.a, f.base+"/jobs", "Two waits", f.worker)
	first := createBlockedTestJob(t, f.a, f.base+"/jobs", "First", "")
	f.wait(job, "one", 200)
	progressOK(t, f.a.call("PATCH", f.base+"/jobs/"+job, f.a.admin, "also-job", map[string]any{"expected_revision": 2, "add_blocker": map[string]any{"kind": "job", "job_id": first}}), 200)
	f.ended("end", "workshop", f.waits("workshop")[0].BlockerID, 0)
	if current := f.job(job); current.Status != "blocked" || f.messages("still waits for something else") != 1 {
		t.Fatalf("job %+v", current)
	}
}

func TestCommandWaitEndsAtItsTimeLimit(t *testing.T) {
	f := newCommandWaitFixture(t)
	job := createBlockedTestJob(t, f.a, f.base+"/jobs", "Lost command", f.worker)
	f.wait(job, "lost", 200)
	deadlines := jobs.NewCommandDeadlines(f.a.store, nil, func(err error) { t.Error(err) })
	if err := deadlines.Settle(t.Context()); err != nil || f.job(job).Status != "blocked" {
		t.Fatalf("the wait ended early: %v", err)
	}
	if _, err := f.a.store.DB().Exec(`UPDATE job_typed_blockers SET deadline_unix=1 WHERE job_id=?`, job); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := deadlines.Settle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if f.job(job).Status != "active" || f.messages("nobody reported how it ended") != 1 {
		t.Fatal("the time limit must wake the worker once")
	}
}

// A worker that nothing can wake must keep waiting in its chat.
func TestCommandWaitNeedsAChatToWake(t *testing.T) {
	f := newCommandWaitFixture(t)
	f.wait(createBlockedTestJob(t, f.a, f.base+"/jobs", "No chat", f.other), "one", 409)
	f.wait(createBlockedTestJob(t, f.a, f.base+"/jobs", "Nobody", ""), "one", 409)
	job := createBlockedTestJob(t, f.a, f.base+"/jobs", "Bad ID", f.worker)
	f.wait(job, "--cancel", 400)
	f.wait(job, "a b", 400)
}

func TestCommandWaitUpgradeKeepsLiveWaits(t *testing.T) {
	f := newCommandWaitFixture(t)
	job := createBlockedTestJob(t, f.a, f.base+"/jobs", "Waiting", f.worker)
	first := createBlockedTestJob(t, f.a, f.base+"/jobs", "First", "")
	progressOK(t, f.a.call("PATCH", f.base+"/jobs/"+job, f.a.admin, "wait-job", map[string]any{"expected_revision": 1, "add_blocker": map[string]any{"kind": "job", "job_id": first}}), 200)
	before := f.job(job)
	for _, statement := range []string{
		`DROP INDEX job_command_waits`,
		`CREATE TABLE kept AS SELECT project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail FROM job_typed_blockers`,
		`DROP TABLE job_typed_blockers`,
		`ALTER TABLE kept RENAME TO job_typed_blockers`,
		`DROP TABLE job_visitors`,
		`DROP TABLE reply_pushes`,
		`DROP TABLE job_files`,
		`DROP INDEX job_change_entries_recent`,
		`DROP TABLE job_requesters`,
		oldProjectUsersTableSQL, dropFinishClosing, dropChangeSize,
		`UPDATE metadata SET value='21' WHERE key='schema:jobs'`,
	} {
		if _, err := f.a.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := jobs.EnsureSchema(t.Context(), f.a.store); err != nil {
		t.Fatal(err)
	}
	if after := f.job(job); len(after.Blockers) != 1 || after.Blockers[0] != before.Blockers[0] {
		t.Fatalf("the upgrade changed a wait: %+v", after.Blockers)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), f.a.store.DB()); err != nil || !match {
		t.Fatalf("upgraded schema differs from baseline: %v", err)
	}
}
