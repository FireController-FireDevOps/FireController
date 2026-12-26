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
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestJobBlockerNotices(t *testing.T) {
	f := setup(t)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	jobs.Register(f.mux, f.store, jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker))
	project := "/api/v1/projects/" + f.other
	newWorker := func(name string) string {
		t.Helper()
		return f.create(project+"/workers", map[string]any{"name": name})
	}
	creator, setter, coordinator := newWorker("Creator"), newWorker("Setter"), newWorker("Coordinator")
	if w := f.do(http.MethodPut, project+"/roles/coordinator", f.admin, "", map[string]any{"expected_revision": 0, "worker_id": coordinator}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	f.route()
	const token = "synthetic-job-blocker-worker-token"
	f.grant(f.other, token, "read", "write")
	newJob := func(creator, status string) string {
		t.Helper()
		w := f.do(http.MethodPost, project+"/jobs", token, creator, map[string]any{"title": "Test job", "status": status, "worker_id": setter})
		var out struct{ ID string }
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID == "" {
			t.Fatal(w.Code, w.Body.String())
		}
		return out.ID
	}
	edit := func(job string, revision int, actor string, fields map[string]any) {
		t.Helper()
		fields["expected_revision"] = revision
		w := f.do(http.MethodPatch, project+"/jobs/"+job, token, actor, fields)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	blocker := func(reason string) map[string]string { return map[string]string{"kind": "text", "text": reason} }
	firstBlocker := func(job string) string {
		t.Helper()
		var id string
		if err := f.store.DB().QueryRow(`SELECT id FROM job_typed_blockers WHERE project_id=? AND job_id=? ORDER BY id LIMIT 1`, f.other, job).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	notices := func(worker, job string, want int) {
		t.Helper()
		got := 0
		for _, body := range pending(t, f.store, worker) {
			if strings.Contains(body, "Job "+job+" needs help.") {
				got++
			}
		}
		if got != want {
			t.Fatalf("%s has %d pending notices for %s, want %d", worker, got, job, want)
		}
	}
	count := func(worker, job string, want int) {
		t.Helper()
		var got int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages m JOIN events e ON e.project_id=m.project_id AND e.resource_id=m.id AND e.event_type='message.sent'
WHERE m.project_id=? AND m.recipient_worker_id=? AND instr(m.body,?)>0`, f.other, worker, "Job "+job+" needs help.").Scan(&got); err != nil || got != want {
			t.Fatalf("%s got %d message.sent events for %s, want %d (%v)", worker, got, job, want, err)
		}
	}
	retire := func(worker string) {
		t.Helper()
		w := f.do(http.MethodPost, project+"/workers/"+worker+"/retire", f.admin, "", struct{}{})
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}

	t.Run("open dedupe remind clear and complete", func(t *testing.T) {
		job := newJob(creator, "active")
		start := time.Now().UTC()
		edit(job, 1, setter, map[string]any{"add_blocker": blocker("Private blocker text")})
		notices(creator, job, 1)
		count(creator, job, 1)
		count(setter, job, 0)
		count(coordinator, job, 0)
		edit(job, 2, setter, map[string]any{"status": "blocked", "progress": map[string]string{"next": "Wait for the answer"}})
		count(creator, job, 1)
		now := start
		m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{}, nil
		}})
		tick := func(offset time.Duration) {
			t.Helper()
			now = start.Add(offset)
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		tick(59 * time.Minute)
		count(creator, job, 1)
		tick(61 * time.Minute)
		count(creator, job, 2)
		notices(creator, job, 1)
		tick(5 * time.Hour)
		count(creator, job, 2)
		tick(5*time.Hour + 2*time.Minute)
		count(creator, job, 3)
		notices(creator, job, 1)
		edit(job, 3, setter, map[string]any{"clear_blocker": map[string]string{"id": firstBlocker(job)}})
		notices(creator, job, 0)
		tick(10 * time.Hour)
		count(creator, job, 3)
		edit(job, 4, setter, map[string]any{"add_blocker": blocker("Another problem")})
		count(creator, job, 4)
		notices(creator, job, 1)
		edit(job, 5, setter, map[string]any{"status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
		notices(creator, job, 0)
		tick(24 * time.Hour)
		count(creator, job, 4)
		notices(f.operator, job, 0)
		w := f.do(http.MethodGet, "/api/v1/projects/"+f.home+"/health/issues?state=all", f.admin, "", nil)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "job_blocked") {
			t.Fatal(w.Code, w.Body.String())
		}
	})

	t.Run("dependency only is quiet", func(t *testing.T) {
		prerequisite, job := newJob(creator, "active"), newJob(creator, "active")
		edit(job, 1, setter, map[string]any{"add_blocker": map[string]string{"kind": "job", "job_id": prerequisite}})
		w := f.do(http.MethodGet, project+"/jobs/"+job+"/status", token, setter, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"blocked"`) {
			t.Fatal(w.Code, w.Body.String())
		}
		count(creator, job, 0)
		count(coordinator, job, 0)
		edit(prerequisite, 1, setter, map[string]any{"status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
		count(creator, job, 0)
	})

	t.Run("explicit blocked status with a parked reason", func(t *testing.T) {
		job := newJob(creator, "parked")
		edit(job, 1, setter, map[string]any{"add_blocker": blocker("Wait for a decision")})
		count(creator, job, 0)
		edit(job, 2, setter, map[string]any{"status": "blocked"})
		count(creator, job, 1)
		edit(job, 3, setter, map[string]any{"status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	})

	t.Run("fallback routing", func(t *testing.T) {
		retired := newWorker("Retiring creator")
		retiredJob := newJob(retired, "active")
		retire(retired)
		for _, tc := range []struct{ name, job, actor, recipient string }{
			{"creator set the blocker", newJob(setter, "active"), setter, coordinator},
			{"creator retired", retiredJob, setter, coordinator},
			{"no bound creator", newJob("", "active"), setter, coordinator},
			{"coordinator set their own blocker", newJob(coordinator, "active"), coordinator, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				edit(tc.job, 1, tc.actor, map[string]any{"status": "blocked", "add_blocker": blocker("Need a decision")})
				count(tc.actor, tc.job, 0)
				count(retired, tc.job, 0)
				if tc.recipient != "" {
					count(tc.recipient, tc.job, 1)
				}
			})
		}
	})
}
