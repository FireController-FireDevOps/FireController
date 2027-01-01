package instancehealth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestJobUsagePausesClocksAndKeepsExistingNotices(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	path := "/api/v1/projects/" + f.other
	worker := func(name string) string { return f.create(path+"/workers", map[string]any{"name": name}) }
	owner, builder, other := worker("Coordinator"), worker("Codex"), worker("Other")
	f.route()
	const token = "synthetic-job-clock-test"
	f.grant(f.other, token, "read", "write")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO project_roles(project_id,role,worker_id,revision,updated_at,actor_id) VALUES(?,'coordinator',?,1,'2027-01-01T00:00:00Z','test')`, f.other, owner)
	exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'codex','DESK','thread','','','')`, f.other, builder)
	create := func(title, worker string, approved bool) string {
		t.Helper()
		body := map[string]any{"title": title, "worker_id": worker}
		if approved {
			body["status"] = "parked"
			body["approved_work"] = "Enable and verify"
		}
		r := f.do("POST", path+"/jobs", token, owner, body)
		var job client.JobReceipt
		if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &job) != nil {
			t.Fatal(r.Code, r.Body.String())
		}
		return job.ID
	}
	quiet, approved := create("Quiet", builder, false), create("Approved", builder, true)
	unrelated := create("Independent", other, false)
	blocked := create("Needs an answer", other, false)
	block := func(id string) {
		t.Helper()
		r := f.do("PATCH", path+"/jobs/"+id, token, other, map[string]any{"expected_revision": 1, "add_blocker": map[string]any{"kind": "person", "worker_id": builder, "text": "Confirm the result"}})
		if r.Code != 200 {
			t.Fatal(r.Code, r.Body.String())
		}
	}
	block(blocked)
	start := time.Now().UTC().Truncate(time.Second)
	now := start
	for _, id := range []string{quiet, approved, unrelated} {
		exec("INSERT INTO job_wait_clocks(project_id,job_id,quiet_since_unix,quiet_timeout_seconds) VALUES(?,?,?,600)", f.other, id, start.Unix())
	}
	check := func(minute int) {
		t.Helper()
		now = start.Add(time.Duration(minute) * time.Minute)
		// Re-create the monitor every time. A restart cannot reset the clocks.
		m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{}, nil
		}})
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	notice := func(worker, id string, want bool) {
		t.Helper()
		if got := strings.Contains(strings.Join(pending(t, f.store, worker), "\n"), id); got != want {
			t.Fatalf("after %s, worker %s notice about %s = %v, want %v", now.Sub(start), worker, id, got, want)
		}
	}
	// Simulate fresh helper reports on the monitor's clock. Use the same
	// transaction as the reporting path for each change in availability.
	usage := func(minute int, held bool) {
		t.Helper()
		at := start.Add(time.Duration(minute) * time.Minute)
		raw, err := json.Marshal(computers.Record{Seen: at, State: computers.OK, Codex: &computers.CodexUsage{Sampled: at.Unix(), Windows: []computers.UsageWindow{}, Reached: held, Held: held}})
		if err != nil {
			t.Fatal(err)
		}
		err = f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO computers(project_id,host,held,record_json) VALUES(?,'desk',0,?)", f.other, string(raw)); err != nil {
				return err
			}
			return core.RefreshJobUsage(ctx, tx, f.other, "", at)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	reminders := func(job string, want int) {
		t.Helper()
		var n int
		if err := f.store.DB().QueryRow("SELECT reminders FROM instance_health_issues WHERE state='open' AND subject=?", f.other+"/"+job).Scan(&n); err != nil || n != want {
			t.Fatalf("after %s, reminders for %s = %d, want %d (%v)", now.Sub(start), job, n, want, err)
		}
	}
	notice(owner, blocked, true)
	// 4 minutes worked, 12 held, 6 still due on the quiet clock.
	for _, minute := range []int{4, 8, 12} {
		usage(minute, true)
		check(minute)
	}
	notice(builder, quiet, false)
	notice(owner, approved, false)
	notice(other, unrelated, true)
	usage(16, false)
	check(21)
	notice(builder, quiet, false)
	notice(owner, approved, false)
	check(23)
	notice(builder, quiet, true)
	notice(owner, approved, true)
	// A second hold starts before the first reminders. It pauses both
	// ownership transfer and "no answer", without opening a new condition.
	for minute := 60; minute < 100; minute += 4 {
		usage(minute, true)
	}
	check(99)
	notice(owner, blocked, true)
	// The other worker is unaffected. Its first reminder still reaches
	// the coordinator while the held worker's earlier messages stay silent.
	for worker, want := range map[string]int{builder: 0, owner: 1} {
		d, err := inbox.ReadWakeDigest(t.Context(), f.store.DB(), f.other, worker, now, true)
		if err != nil || d.Pending != want || want == 1 && (d.Oldest == nil || !strings.Contains(d.Oldest.Preview, unrelated)) {
			t.Fatalf("wake for %s should contain only unrelated job %s, want %d: %+v %+v %v", worker, unrelated, want, d, d.Oldest, err)
		}
		connector, err := inbox.ReadConnectorWakeSummary(t.Context(), f.store.DB(), f.other, worker, now)
		if err != nil || connector.Pending != want {
			t.Fatalf("held job triggered a connector wake: %+v %v", connector, err)
		}
	}
	reminders(quiet, 0)
	reminders(blocked, 0)
	usage(100, false)
	check(111)
	d, err := inbox.ReadWakeDigest(t.Context(), f.store.DB(), f.other, builder, now, true)
	if err != nil || d.Pending != 0 {
		t.Fatalf("backlog woke a recovered job too soon: %+v %v", d, err)
	}
	notice(builder, quiet, true)
	reminders(quiet, 0)
	reminders(blocked, 0)
	check(113)
	reminders(blocked, 1)
	notice(owner, quiet, false)
	check(124)
	notice(owner, quiet, true)
	reminders(quiet, 1)
	d, err = inbox.ReadWakeDigest(t.Context(), f.store.DB(), f.other, builder, now, true)
	if err != nil || d.Pending != 1 {
		t.Fatalf("recovered job missing from wake: %+v %v", d, err)
	}
	for _, minute := range []int{302, 304} {
		check(minute)
		var n int
		if err := f.store.DB().QueryRow("SELECT count(*) FROM job_log WHERE job_id=? AND kind='no_answer'", quiet).Scan(&n); err != nil || n != (minute-302)/2 {
			t.Fatalf("minute %d: got %d no_answer records (%v)", minute, n, err)
		}
	}
	var moved, seconds int64
	if err := f.store.DB().QueryRow("SELECT c.quiet_since_unix,sum(h.until_unix-h.started_unix) FROM job_wait_clocks c JOIN job_usage_holds h USING(project_id,job_id) WHERE c.job_id=?", quiet).Scan(&moved, &seconds); err != nil || moved != start.Unix() || seconds != 52*60 {
		t.Fatalf("movement %d held %d: %v", moved, seconds, err)
	}
}

func TestJobUsageDefersOpeningUntilRecovery(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	path := "/api/v1/projects/" + f.home
	if _, err := f.store.DB().Exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'codex','DESK','thread','','','')`, f.home, f.operator); err != nil {
		t.Fatal(err)
	}
	report := computerReport(0, 5000)
	report.Session = "test"
	send := func(held bool) {
		t.Helper()
		report.Codex = &computers.CodexUsage{Sampled: time.Now().Unix(), Windows: []computers.UsageWindow{}, Reached: true, Held: held}
		if r := f.do("POST", path+"/wake/computer", f.admin, "", report); r.Code != 200 {
			t.Fatal(r.Code, r.Body.String())
		}
	}
	send(true)
	const token = "synthetic-usage-job-opening"
	f.grant(f.home, token, "read", "write")
	r := f.do("POST", path+"/jobs", token, f.observer, map[string]any{"title": "Help", "worker_id": f.operator})
	var job client.JobReceipt
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &job) != nil {
		t.Fatal(r.Code, r.Body.String())
	}
	r = f.do("PATCH", path+"/jobs/"+job.ID, token, f.operator, map[string]any{"expected_revision": 1, "add_blocker": map[string]any{"kind": "text", "text": "Waiting for help"}})
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	for _, held := range []bool{true, false, false} {
		send(held)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND instr(body,?)>0`, f.observer, "Job "+job.ID+" needs help.").Scan(&count); err != nil || held && count != 0 || !held && count != 1 {
			t.Fatalf("held=%t openings=%d: %v", held, count, err)
		}
	}
}

// The job and its named contact can be on different computers. Their
// intervals overlap. The last helper disappears, so its evidence expires.
func TestJobUsageOverlapAndExpiry(t *testing.T) {
	f := setup(t)
	jobs.Register(f.mux, f.store)
	path := "/api/v1/projects/" + f.home
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("DROP TABLE job_usage_holds")
	exec("UPDATE metadata SET value='29' WHERE key='schema:jobs'")
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), f.store.DB()); err != nil || !match {
		t.Fatalf("upgrade differs from baseline: %v", err)
	}
	var job client.JobReceipt
	created := f.do("POST", path+"/jobs", f.admin, "", map[string]any{"title": "Work", "worker_id": f.operator})
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &job) != nil {
		t.Fatal(created.Code, created.Body.String())
	}
	id := job.ID
	r := f.do("PATCH", path+"/jobs/"+id, f.admin, "", map[string]any{"expected_revision": 1, "add_blocker": map[string]any{"kind": "person", "worker_id": f.observer, "text": "Confirm"}})
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	start := time.Now().UTC()
	for i, worker := range []string{f.operator, f.observer} {
		at := start.Add(time.Duration(i) * 3 * time.Minute)
		host := []string{"first", "second"}[i]
		exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'codex',?,'thread','','','')`, f.home, worker, host)
		raw, err := json.Marshal(computers.Record{Seen: at, State: computers.OK, Codex: &computers.CodexUsage{Sampled: at.Unix(), Windows: []computers.UsageWindow{}, Reached: true, Held: true}})
		if err != nil {
			t.Fatal(err)
		}
		exec("INSERT INTO computers(project_id,host,held,record_json) VALUES(?,?,0,?)", f.home, host, string(raw))
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error { return core.RefreshJobUsage(ctx, tx, f.home, "", at) }); err != nil {
			t.Fatal(err)
		}
	}
	var intervals, seconds int
	if err := f.store.DB().QueryRow("SELECT count(*),sum(until_unix-started_unix) FROM job_usage_holds WHERE job_id=?", id).Scan(&intervals, &seconds); err != nil || intervals != 1 || seconds != 8*60 {
		t.Fatalf("expected one eight-minute hold, got %d, %d s: %v", intervals, seconds, err)
	}
}
