package instancehealth_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

// The operators hear about a project that has had no working coordinator for
// an hour, and a restart neither resolves nor repeats it.
func TestMissingCoordinatorHealthLifecycle(t *testing.T) {
	f := setup(t)
	now := time.Date(2026, 12, 24, 7, 0, 0, 0, time.UTC)
	config := instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }}
	monitor := instancehealth.New(f.store, config)
	row := func(project string) (state, detail string, count int) {
		t.Helper()
		if err := monitor.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := f.store.DB().QueryRow(`SELECT count(*),coalesce(max(CASE WHEN state='open' THEN 'open' ELSE 'resolved' END),''),coalesce(max(detail),'') FROM instance_health_issues WHERE kind='contact_missing' AND subject=?`, project).Scan(&count, &state, &detail); err != nil {
			t.Fatal(err)
		}
		return state, detail, count
	}
	role := func(worker string, revision int) {
		t.Helper()
		if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/roles/coordinator", f.admin, "", map[string]any{"worker_id": worker, "expected_revision": revision}); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if _, _, count := row(f.home); count != 0 {
		t.Fatal("a new project was reported at once")
	}
	now = now.Add(time.Hour)
	state, detail, _ := row(f.home)
	if state != "open" || !strings.Contains(detail, "Home has no coordinator") {
		t.Fatalf("after an hour: %q %q", state, detail)
	}
	if _, _, count := row(f.other); count != 0 {
		t.Fatal("a project without workers was reported")
	}
	monitor = instancehealth.New(f.store, config)
	if state, _, count := row(f.home); state != "open" || count != 1 {
		t.Fatalf("after a restart: %q, %d issues", state, count)
	}
	role(f.observer, 0)
	if state, _, _ := row(f.home); state != "resolved" {
		t.Fatalf("with a coordinator: %q", state)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'')`, f.home, f.observer); err != nil {
		t.Fatal(err)
	}
	row(f.home)
	now = now.Add(2 * time.Hour)
	if state, _, _ := row(f.home); state != "resolved" {
		t.Fatal("a paused coordinator counted as missing")
	}
	if w := f.do(http.MethodPost, "/api/v1/projects/"+f.home+"/workers/"+f.observer+"/retire", f.admin, "", map[string]any{"reason": "done"}); w.Code >= 300 {
		t.Fatal(w.Code, w.Body.String())
	}
	row(f.home)
	now = now.Add(time.Hour)
	if state, _, _ := row(f.home); state != "open" {
		t.Fatal("a retired coordinator did not count as missing")
	}
}
