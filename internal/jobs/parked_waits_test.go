package jobs_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func (f commandWaitFixture) park(title, worker string, wait map[string]any) string {
	f.Helper()
	id := createBlockedTestJob(f.T, f.a, f.base+"/jobs", title, worker)
	edit := map[string]any{"expected_revision": 1, "status": "parked"}
	if wait != nil {
		edit["add_blocker"] = wait
	}
	progressOK(f.T, f.a.call("PATCH", f.base+"/jobs/"+id, f.a.admin, "park-"+id, edit), 200)
	return id
}
func (f commandWaitFixture) settle() {
	f.Helper()
	if err := jobs.NewCommandDeadlines(f.a.store, nil, func(err error) { f.Error(err) }).Settle(f.Context()); err != nil {
		f.Fatal(err)
	}
}

func TestParkedWaitsGroupOnceAndStayParked(t *testing.T) {
	f := newCommandWaitFixture(t)
	project := strings.TrimPrefix(f.base, "/api/v1/projects/")
	if err := inbox.EnsureSchema(t.Context(), f.a.store); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.a.store.DB().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE projects SET github_repository_id=73 WHERE id=?", project)
	first := createBlockedTestJob(t, f.a, f.base+"/jobs", "Put batch live", "")
	batch := f.park("batch", f.worker, map[string]any{"kind": "job", "job_id": first})
	pr := f.park("pull", f.worker, map[string]any{"kind": "pr_merged", "pull_number": 19})
	date := f.park("date", f.worker, map[string]any{"kind": "date", "until": "2020-01-01T15:20:30Z"})
	future := f.park("later", f.worker, map[string]any{"kind": "date", "until": "2099-03-01T00:00:00Z"})
	idea := f.park("idea", f.worker, map[string]any{"kind": "idea"})
	manual := f.park("review", f.worker, map[string]any{"kind": "text", "text": "a decision"})
	noOwner := f.park("unassigned", "", map[string]any{"kind": "job", "job_id": first})
	a := f.park("old", f.worker, nil)
	b := f.park("older", "", nil)
	exec("DELETE FROM job_parked_notices WHERE job_id IN (?,?)", a, b)
	finishTestJob(t, f.a, f.base+"/jobs", f.a.admin, first)
	if err := f.a.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return jobs.ObservePullBlockers(nil)(ctx, tx, project, 73, 19, "merged", "")
	}); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if f.messages("parked jobs") != 1 || f.messages(manual) != 0 || f.messages(idea) != 0 || f.messages(future) != 0 {
		t.Fatal("expected one notice for ended waits only")
	}
	for _, id := range []string{batch, pr, date} {
		if j := f.job(id); j.Status != "parked" || len(j.Blockers) != 0 || f.messages(id) != 1 {
			t.Fatalf("missing clear or message for %+v", j)
		}
	}
	exec("INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES(?,'coordinator',?,1,'admin','2027-01-01T00:00:00Z')", project, f.other)
	exec("UPDATE job_parked_notices SET due_unix=1 WHERE job_id=?", manual)
	f.settle()
	f.settle()
	if f.messages("parked jobs") != 2 || f.messages(manual) != 1 || len(f.job(manual).Blockers) != 1 {
		t.Fatal("manual wait should be reviewed once, never cleared")
	}
	var count int
	var body string
	if err := f.a.store.DB().QueryRow("SELECT count(*),coalesce(max(body),'') FROM inbox_messages WHERE recipient_worker_id=?", f.other).Scan(&count, &body); err != nil || count != 1 || !strings.Contains(body, noOwner) || !strings.Contains(body, a) || !strings.Contains(body, b) {
		t.Fatalf("expected one coordinator list when role filled: %d %q %v", count, body, err)
	}
}

func TestParkedUsageNeedsFreshRecovery(t *testing.T) {
	f := newCommandWaitFixture(t)
	if err := instancehealth.EnsureSchema(t.Context(), f.a.store); err != nil {
		t.Fatal(err)
	}
	project := strings.TrimPrefix(f.base, "/api/v1/projects/")
	id := f.park("usage", f.worker, map[string]any{"kind": "codex_usage", "worker_id": f.worker})
	f.settle()
	report := func(at time.Time, out bool) {
		raw, err := json.Marshal(computers.Record{Seen: at, State: computers.OK, Codex: &computers.CodexUsage{Sampled: at.Unix(), Reached: out, Held: out, Windows: []computers.UsageWindow{}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.a.store.DB().Exec("INSERT OR REPLACE INTO computers(project_id,host,held,record_json) VALUES(?,'workshop',0,?)", project, string(raw)); err != nil {
			t.Fatal(err)
		}
		f.settle()
	}
	report(time.Now().Add(-time.Hour), false)
	report(time.Now(), true)
	if len(f.job(id).Blockers) != 1 || f.messages(id) != 0 {
		t.Fatal("missing, stale or held usage was taken as recovery")
	}
	report(time.Now(), false)
	f.settle()
	if len(f.job(id).Blockers) != 0 || f.messages(id) != 1 {
		t.Fatal("fresh usage did not end the wait once")
	}
}

func TestParkedWaitUpgradeKeepsCommandAndHistory(t *testing.T) {
	f := newCommandWaitFixture(t)
	id := createBlockedTestJob(t, f.a, f.base+"/jobs", "running", f.worker)
	f.wait(id, "one", 200)
	before := f.job(id)
	if _, err := f.a.store.DB().Exec("DROP TABLE job_parked_notices; UPDATE metadata SET value='28' WHERE key='schema:jobs'"); err != nil {
		t.Fatal(err)
	}
	if err := jobs.EnsureSchema(t.Context(), f.a.store); err != nil {
		t.Fatal(err)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), f.a.store.DB()); err != nil || !match {
		t.Fatalf("upgrade differs from baseline: %v", err)
	}
	if after := f.job(id); after.Revision != before.Revision || len(after.Blockers) != 1 || after.Blockers[0] != before.Blockers[0] {
		t.Fatal("upgrade changed command wait")
	}
	for _, bad := range []jobblocker.Input{{Kind: "date"}, {Kind: "date", Until: "2027-01-01T05:00:00"}, {Kind: "idea", Text: "ignored"}, {Kind: "codex_usage"}, {Kind: "job", JobID: "one", Until: "2020-01-01T00:00:00Z"}} {
		if bad.Valid() {
			t.Fatalf("invalid wait accepted: %v", bad)
		}
	}
}

func TestWaitForJobChangeCannotMissOrStealCompletion(t *testing.T) {
	f := newCommandWaitFixture(t)
	base := f.base + "/jobs"
	target := createBlockedTestJob(t, f.a, base, "Target", "")
	watch := createBlockedTestJob(t, f.a, base, "Watching", f.worker)
	done := f.park("completion", f.worker, map[string]any{"kind": "job", "job_id": target})
	wait := func(job, other string, revision, since int, want int) {
		t.Helper()
		progressOK(t, f.a.call("PATCH", base+"/"+job, f.a.admin, "watch-"+job+other, map[string]any{
			"expected_revision": revision, "add_blocker": map[string]any{"kind": "job_changed", "job_id": other, "since_revision": since},
		}), want)
	}
	wait(watch, target, 1, 1, 200)
	wait(target, watch, 1, 2, 400)
	f.settle()
	if len(f.job(watch).Blockers) != 1 || f.messages(watch) != 0 {
		t.Fatal("unchanged job released its waiter")
	}
	progressOK(t, f.a.call("PATCH", base+"/"+target, f.a.admin, "move", map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "Progress"}}), 200)
	late := createBlockedTestJob(t, f.a, base, "Late", f.worker)
	wait(late, target, 1, 1, 409)
	f.settle()
	f.settle()
	if f.job(watch).Status != "active" || f.messages(watch) != 1 || len(f.job(done).Blockers) != 1 {
		t.Fatal("change must wake only the worker watching progress, once")
	}
	parked := f.park("watch-end", f.worker, map[string]any{"kind": "job_changed", "job_id": target, "since_revision": 2})
	progressOK(t, f.a.call("PATCH", base+"/"+target, f.a.admin, "finish", map[string]any{"expected_revision": 2, "status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}}), 200)
	f.settle()
	f.settle()
	if f.messages("parked jobs") != 1 || f.messages(parked) != 1 || f.messages(done) != 1 || f.messages(watch) != 1 {
		t.Fatal("completion must group both parked waits without repeating the first notice")
	}
}
