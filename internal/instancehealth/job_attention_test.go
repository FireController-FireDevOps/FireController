package instancehealth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func TestJobQuietAndLaunchAttention(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	project := "/api/v1/projects/" + f.other
	creator := f.create(project+"/workers", map[string]any{"name": "Creator"})
	launcher := f.create(project+"/workers", map[string]any{"name": "Launcher"})
	require := func(method, path, token, worker string, input, out any, want int) {
		t.Helper()
		r := f.do(method, path, token, worker, input)
		if r.Code != want || out != nil && json.Unmarshal(r.Body.Bytes(), out) != nil {
			t.Fatalf("%s %s: %d, expected %d: %s", method, path, r.Code, want, r.Body.String())
		}
	}
	const token = "synthetic-job-attention-worker-token"
	f.grant(f.other, token, "read", "write")
	f.route()
	health := "/api/v1/projects/" + f.home + "/health"
	var quiet, waiting client.JobReceipt
	require(http.MethodPost, project+"/jobs", token, creator, map[string]any{"title": "Quiet example", "worker_id": launcher}, &quiet, 201)
	require(http.MethodPost, project+"/jobs", token, creator, map[string]any{"title": "Waiting example", "worker_id": launcher}, &waiting, 201)
	require(http.MethodPatch, project+"/jobs/"+quiet.ID, token, creator, map[string]any{"expected_revision": 1, "quiet_timeout_seconds": 1800}, nil, 200)
	require(http.MethodPatch, project+"/jobs/"+waiting.ID, token, creator, map[string]any{"expected_revision": 1, "quiet_timeout_seconds": 1800, "add_blocker": map[string]any{"kind": "text", "text": "Waiting for a decision"}}, nil, 200)
	var launch workerspawn.Receipt
	require(http.MethodPost, project+"/workers/spawn", token, launcher, workerspawn.Request{WorkerType: "temporary", Name: "Spawned", RoleBrief: "Run assigned work", Title: "Launch example", Brief: "Scope", Host: "fixture", Kind: "codex", Model: "fixture-model", Effort: "high"}, &launch, 200)
	start := time.Now().UTC()
	now := start
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	tick := func(age time.Duration) {
		t.Helper()
		now = start.Add(age)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	active := func(owner, content string) int {
		t.Helper()
		count := 0
		for _, body := range pending(t, f.store, owner) {
			if strings.Contains(body, content) {
				count++
			}
		}
		return count
	}
	tick(9 * time.Minute)
	if active(launcher, launch.JobID) != 0 {
		t.Fatal("startup notice before deadline")
	}
	tick(11 * time.Minute)
	if active(launcher, launch.JobID) != 1 || active(creator, launch.JobID) != 0 {
		t.Fatal("startup notice not routed to launcher")
	}
	tick(31 * time.Minute)
	if active(launcher, quiet.ID) != 1 || active(creator, quiet.ID) != 0 || active(launcher, waiting.ID) != 0 {
		t.Fatal("quiet notice was missed or a legitimate wait was flagged")
	}
	// A plain project reader sees its project's stuck work but no platform
	// faults; the operations home project shows none of it.
	var list instancehealth.IssueList
	require(http.MethodGet, project+"/health/issues?stuck_work=true", token, creator, nil, &list, 200)
	if list.Visible || len(list.StuckWork) != 2 || active(f.operator, quiet.ID) != 0 || active(f.operator, launch.JobID) != 0 {
		t.Fatalf("work conditions left the owner/stuck-work surfaces: %+v", list)
	}
	for _, work := range list.StuckWork {
		if work.ProjectID != f.other || strings.Contains(work.Detail, " · ") {
			t.Fatalf("stuck work row not for this project page: %+v", work)
		}
	}
	var home instancehealth.IssueList
	require(http.MethodGet, health+"/issues?stuck_work=true", f.admin, "", nil, &home, 200)
	if !home.Visible || len(home.StuckWork) != 0 {
		t.Fatalf("operations home showed another project's work: %+v", home)
	}
	for _, issue := range home.Issues {
		if issue.Kind == "job_quiet" || issue.Kind == "worker_startup_missing" {
			t.Fatal("work condition entered fault list")
		}
	}
	tick(92 * time.Minute)
	var reminders int
	if err := f.store.DB().QueryRow(`SELECT reminders FROM instance_health_issues WHERE kind='job_quiet' AND subject=?`, f.other+"/"+quiet.ID).Scan(&reminders); err != nil || reminders != 1 {
		t.Fatalf("first quiet reminder = %d: %v", reminders, err)
	}
	// The assigned agent has not moved it, so the first reminder is its creator's.
	if active(creator, quiet.ID) != 1 || active(launcher, quiet.ID) != 1 {
		t.Fatal("quiet job did not reach its creator after the assigned worker")
	}
	startup := project + "/workers/launches/" + launch.LaunchID + "/startup-receipt"
	require(http.MethodPost, startup, token, creator, struct{}{}, nil, 404)
	require(http.MethodPost, startup, token, launch.WorkerID, struct{}{}, nil, 409)
	require(http.MethodPut, project+"/workers/"+launch.WorkerID+"/wake-location", token, launch.WorkerID, map[string]any{"kind": "codex", "host": "fixture", "target": "01a1fb81-dc7a-7f33-bdee-00000000000a"}, nil, 200)
	require(http.MethodPost, startup, token, launch.WorkerID, struct{}{}, nil, 200)
	require(http.MethodPatch, project+"/jobs/"+quiet.ID, token, creator, map[string]any{"expected_revision": 2, "status": "parked", "progress": map[string]any{"summary": "Resumed and handed over"}}, nil, 200)
	tick(95 * time.Minute)
	if active(launcher, launch.JobID) != 0 || active(creator, quiet.ID) != 0 || active(launcher, quiet.ID) != 0 {
		t.Fatal("recovery left pending reminders")
	}
	list = instancehealth.IssueList{}
	require(http.MethodGet, health+"/issues?stuck_work=true", f.admin, "", nil, &list, 200)
	if len(list.StuckWork) > 0 {
		t.Fatal("recovery left stuck work", list.StuckWork)
	}
}

// A paused worker cannot act on its quiet job, so the project's coordinator hears,
// once per reminder, and the paused worker does not.
func TestQuietJobOnPausedWorkerReachesCoordinator(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	project := "/api/v1/projects/" + f.other
	creator := f.create(project+"/workers", map[string]any{"name": "Creator"})
	coordinator := f.create(project+"/workers", map[string]any{"name": "Coordinator"})
	idle := f.create(project+"/workers", map[string]any{"name": "Idle"})
	const token = "synthetic-paused-attention-worker-token"
	f.grant(f.other, token, "read", "write")
	f.route()
	r := f.do(http.MethodPost, project+"/jobs", token, creator, map[string]any{"title": "Stranded", "worker_id": idle})
	var job client.JobReceipt
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &job) != nil {
		t.Fatal(r.Code, r.Body.String())
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO project_roles(project_id,role,worker_id,revision,updated_at,actor_id) VALUES(?,'coordinator',?,1,'2026-12-22T00:00:00Z','test')`, f.other, coordinator)
	exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'away')`, f.other, idle)
	start := time.Now().UTC()
	now := start
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	check := func(age time.Duration, want map[string]int) {
		t.Helper()
		now = start.Add(age)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for worker, count := range want {
			got := 0
			for _, body := range pending(t, f.store, worker) {
				if strings.Contains(body, job.ID) && strings.Contains(body, "is paused") && strings.Contains(body, "away") {
					got++
				}
			}
			if got != count {
				t.Fatalf("after %s worker %s has %d notices, want %d", age, worker, got, count)
			}
		}
	}
	told := map[string]int{coordinator: 1, creator: 0, idle: 0}
	check(239*time.Minute, map[string]int{coordinator: 0})
	check(241*time.Minute, told)
	check(245*time.Minute, told)
	check(305*time.Minute, told) // The reminder replaces the first notice.
	// With the coordinator paused as well, the job's creator takes over.
	exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'')`, f.other, coordinator)
	check(550*time.Minute, map[string]int{coordinator: 0, creator: 1, idle: 0})
}

// Approved work left on a stopped job must reach someone who can start it, and
// an ordinary parked job must not.
func TestApprovedWorkNobodyIsDoingReachesCoordinator(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	project := "/api/v1/projects/" + f.other
	builder := f.create(project+"/workers", map[string]any{"name": "Builder"})
	coordinator := f.create(project+"/workers", map[string]any{"name": "Coordinator"})
	const token = "synthetic-approved-attention-worker-token"
	f.grant(f.other, token, "read", "write")
	f.route()
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles(project_id,role,worker_id,revision,updated_at,actor_id) VALUES(?,'coordinator',?,1,'2026-12-22T00:00:00Z','test')`, f.other, coordinator); err != nil {
		t.Fatal(err)
	}
	send := func(method, path string, want int, body map[string]any) string {
		t.Helper()
		r := f.do(method, path, token, builder, body)
		var got client.JobReceipt
		if r.Code != want || json.Unmarshal(r.Body.Bytes(), &got) != nil {
			t.Fatal(method, path, r.Code, r.Body.String())
		}
		return got.ID
	}
	parked := func(title, approved string) string {
		return send(http.MethodPost, project+"/jobs", 201, map[string]any{"title": title, "worker_id": builder, "status": "parked", "approved_work": approved})
	}
	plain, approved, gate := parked("Plain", ""), parked("Approved", "The other two parts"), parked("Gate", "")
	waits := parked("Waits", "The last part")
	send(http.MethodPatch, project+"/jobs/"+waits, 200, map[string]any{"expected_revision": 1, "add_blocker": map[string]any{"kind": "job", "job_id": gate}})
	// Only text says why this one waits, and nobody is reminded of that.
	send(http.MethodPatch, project+"/jobs/"+approved, 200, map[string]any{"expected_revision": 1, "add_blocker": map[string]any{"kind": "text", "text": "Paused for now"}})
	start := time.Now().UTC()
	now := start
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	check := func(age time.Duration, want int) {
		t.Helper()
		now = start.Add(age)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		notices := strings.Join(pending(t, f.store, coordinator), "\n")
		if strings.Count(notices, approved) != want || want > 0 && !strings.Contains(notices, "The other two parts") {
			t.Fatalf("after %s the coordinator has: %s", age, notices)
		}
		if strings.Contains(notices, plain) || strings.Contains(notices, waits) || len(pending(t, f.store, builder)) != 0 {
			t.Fatalf("after %s someone was told about a job that may wait: %s", age, notices)
		}
	}
	check(239*time.Minute, 0)
	check(241*time.Minute, 1)
	check(305*time.Minute, 1)
	send(http.MethodPatch, project+"/jobs/"+approved, 200, map[string]any{"expected_revision": 2, "approved_work": ""})
	check(310*time.Minute, 0)
}

// A finished job that only lacks its check says that, not that nobody works.
func TestQuietJobWaitingForItsCheckSaysSo(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	project := "/api/v1/projects/" + f.other
	builder := f.create(project+"/workers", map[string]any{"name": "Builder"})
	const token = "synthetic-unchecked-attention-worker-token"
	f.grant(f.other, token, "read", "write")
	f.route()
	r := f.do(http.MethodPost, project+"/jobs", token, builder, map[string]any{"title": "Built", "worker_id": builder, "done_when": "People use it", "needs_check": true})
	var job client.JobReceipt
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &job) != nil {
		t.Fatal(r.Code, r.Body.String())
	}
	if r = f.do(http.MethodPatch, project+"/jobs/"+job.ID, token, builder, map[string]any{"expected_revision": 1, "result": map[string]any{"delivered": "It is live"}, "what_changed": map[string]any{"size": "none"}}); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	now := time.Now().UTC().Add(5 * time.Hour)
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if notices := strings.Join(pending(t, f.store, builder), "\n"); !strings.Contains(notices, job.ID) || !strings.Contains(notices, "waits for a check") || strings.Contains(notices, "park it") {
		t.Fatalf("the notice doesn't say what is missing: %s", notices)
	}
}

// The job's history says what became of a quiet agent, once each, and starts
// over when the job moves.
func TestQuietAgentIsRecordedInTheJobHistory(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	project := "/api/v1/projects/" + f.other
	reachable := f.create(project+"/workers", map[string]any{"name": "Reachable"})
	lost := f.create(project+"/workers", map[string]any{"name": "Lost"})
	const token = "synthetic-quiet-history-worker-token"
	f.grant(f.other, token, "read", "write")
	f.route()
	create := func(worker string) string {
		t.Helper()
		var job client.JobReceipt
		r := f.do(http.MethodPost, project+"/jobs", token, worker, map[string]any{"title": "Work", "worker_id": worker})
		if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &job) != nil {
			t.Fatal(r.Code, r.Body.String())
		}
		return job.ID
	}
	if r := f.do(http.MethodPut, project+"/workers/"+reachable+"/wake-location", token, reachable, map[string]any{"kind": "codex", "host": "fixture", "target": "01a1fb81-dc7a-7f33-bdee-00000000000a"}); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	asked, silent := create(reachable), create(lost)
	start := time.Now().UTC()
	now := start
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	check := func(age time.Duration, wantAsked, wantSilent string) {
		t.Helper()
		now = start.Add(age)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for job, want := range map[string]string{asked: wantAsked, silent: wantSilent} {
			var got string
			if err := f.store.DB().QueryRow(`SELECT coalesce(group_concat(kind,' '),'') FROM (SELECT kind FROM job_log WHERE job_id=? ORDER BY sequence)`, job).Scan(&got); err != nil || got != want {
				t.Fatalf("after %s the history says %q, want %q: %v", age, got, want, err)
			}
		}
	}
	check(239*time.Minute, "", "")
	check(241*time.Minute, "quiet", "unreachable")
	check(7*time.Hour, "quiet", "unreachable")
	check(8*time.Hour+2*time.Minute, "quiet no_answer", "unreachable")
	check(9*time.Hour, "quiet no_answer", "unreachable")
	if _, err := f.store.DB().Exec(`INSERT OR REPLACE INTO job_wait_clocks(project_id,job_id,quiet_since_unix,quiet_timeout_seconds) VALUES(?,?,?,0)`, f.other, asked, start.Add(9*time.Hour+time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	check(14*time.Hour, "quiet no_answer quiet", "unreachable")
}
