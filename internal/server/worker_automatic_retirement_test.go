package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

const retirementChat = "01a0b000-1000-7000-8000-000000000123"

type autoRetirementFixture struct {
	*fixture
	t                              *testing.T
	project, starter, worker, base string
}

func automaticFixture(t *testing.T, claim bool) autoRetirementFixture {
	t.Helper()
	f, project, starter, worker := retirementFixture(t)
	a := autoRetirementFixture{f, t, project, starter, worker, "/api/v1/projects/" + project}
	a.call(http.MethodPost, "/workers/"+worker+"/type", `{"worker_type":"temporary","expected_worker_type":"permanent"}`, 200)
	a.exec(`UPDATE worker_lifecycles SET idle_since=unixepoch()-86401,started_by=? WHERE project_id=? AND worker_id=?`, starter, project, worker)
	if claim {
		a.exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at)
 VALUES(?,?,1,'codex','desk',?,'test',?,'2026-01-02T00:00:00Z')`, project, worker, retirementChat, worker)
		a.exec(`INSERT INTO worker_host_wake_claims(project_id,worker_id,generation) VALUES(?,?,1)`, project, worker)
	}
	return a
}

func (a autoRetirementFixture) call(method, path, body string, want int) map[string]any {
	a.t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-FC-Worker-Lifecycle", "1")
		a.handler.ServeHTTP(w, r)
	})
	return require(a.t, request(handler, method, a.base+path, a.admin, core.NewID("test"), a.starter, body), want)
}

func (a autoRetirementFixture) exec(query string, args ...any) {
	a.t.Helper()
	if _, err := a.store.DB().Exec(query, args...); err != nil {
		a.t.Fatal(err)
	}
}

func (a autoRetirementFixture) retire() bool {
	a.t.Helper()
	response := a.call("POST", "/wake/temporary-workers/"+a.worker+"/retire",
		`{"host":"desk","target":"`+retirementChat+`","generation":1}`, 200)
	return response["retired"] == true
}

func TestAutomaticRetirementGuards(t *testing.T) {
	for _, guard := range []string{"permanent", "untyped", "role holder", "last operator", "paused", "active job", "blocked job", "parked job", "recent activity", "different claim", "unsupported chat", "archived project"} {
		t.Run(guard, func(t *testing.T) {
			a := automaticFixture(t, true)
			switch guard {
			case "permanent":
				a.exec(`UPDATE worker_lifecycles SET worker_type='permanent' WHERE project_id=? AND worker_id=?`, a.project, a.worker)
			case "untyped":
				a.exec(`DELETE FROM worker_lifecycles WHERE project_id=? AND worker_id=?`, a.project, a.worker)
			case "role holder":
				a.exec(`INSERT INTO project_roles VALUES(?,'coordinator',?,1,'test','2026-01-02T00:00:00Z')`, a.project, a.worker)
			case "last operator":
				a.exec(`INSERT INTO instance_operators VALUES(?,?)`, a.project, a.worker)
			case "paused":
				a.exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'test')`, a.project, a.worker)
			case "active job", "blocked job", "parked job":
				status := guard[:len(guard)-4]
				a.exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
 VALUES(?,'job_fixture','Synthetic work','',?,?,1,'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z')`, a.project, a.worker, status)
			case "recent activity":
				a.exec(`UPDATE worker_lifecycles SET idle_since=unixepoch() WHERE project_id=? AND worker_id=?`, a.project, a.worker)
			case "different claim":
				a.exec(`UPDATE worker_host_wake_claims SET generation=2 WHERE project_id=? AND worker_id=?`, a.project, a.worker)
			case "unsupported chat":
				a.exec(`UPDATE worker_wake_locations SET kind='claude' WHERE project_id=? AND worker_id=?`, a.project, a.worker)
			case "archived project":
				a.exec(`INSERT INTO project_archives VALUES(?,'2026-01-02T00:00:00Z','test')`, a.project)
				a.call("POST", "/wake/temporary-workers/"+a.worker+"/retire", `{"host":"desk","target":"`+retirementChat+`","generation":1}`, 409)
				return
			}
			if a.retire() {
				t.Fatal("protected worker retired")
			}
		})
	}
}

func TestAutomaticRetirementForwardsWorkAndRestartsClockOnRestore(t *testing.T) {
	a := automaticFixture(t, true)
	a.exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
 VALUES(?,'job_fixture','Synthetic work','',?,'completed',1,'2026-01-02T00:00:00.000000000Z','2026-01-02T00:00:00.000000000Z')`, a.project, a.worker)
	a.call("PUT", "/roles/coordinator", `{"worker_id":"`+a.starter+`","expected_revision":0}`, 200)
	note := a.call("POST", "/notes", `{"worker_id":"","phase":"","job_id":"job_fixture","kind":"reminder","body":"Check synthetic work"}`, 201)["id"].(string)
	message := a.call("POST", "/messages", `{"recipient_worker_id":"`+a.worker+`","body":"A synthetic handoff"}`, 201)["id"].(string)
	response := request(a.handler, "GET", a.base+"/wake/temporary-workers?host=DESK", a.admin, "", "", "")
	var page client.Page[client.TemporaryWorkerCandidate]
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &page) != nil || len(page.Items) != 1 ||
		page.Items[0].WorkerID != a.worker || page.Items[0].Target != retirementChat || page.Items[0].Generation != 1 {
		t.Fatalf("candidate page %d %s", response.Code, response.Body.String())
	}
	if !a.retire() || a.retire() {
		t.Fatal("automatic retirement did not commit exactly once")
	}
	moved := a.call("GET", "/messages/"+message, "", 200)
	if moved["recipient_worker_id"] != a.starter {
		t.Fatal("pending message did not move", moved)
	}
	var target, job, reason, mode string
	var revision, total int
	if err := a.store.DB().QueryRow(`SELECT worker_id,coalesce(job_id,''),revision FROM notes WHERE id=?`, note).Scan(&target, &job, &revision); err != nil || target != a.starter || job != "" || revision != 2 {
		t.Fatal("note was not reassigned", target, job, revision, err)
	}
	if err := a.store.DB().QueryRow(`SELECT job_id FROM note_revisions WHERE note_id=? AND revision=1`, note).Scan(&job); err != nil || job != "job_fixture" {
		t.Fatal("lost original note target", job, err)
	}
	if err := a.store.DB().QueryRow(`SELECT json_extract(payload_json,'$.mode'),json_extract(payload_json,'$.reason') FROM events WHERE event_type='workers.retired' AND resource_id=?`, a.worker).Scan(&mode, &reason); err != nil || mode != "automatic" || reason != "temporary_worker_idle" {
		t.Fatal("missing retirement reason", mode, reason, err)
	}
	if err := a.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=?`, a.project).Scan(&total); err != nil || total != 1 {
		t.Fatal("unexpected retirement notice", total, err)
	}
	a.call("POST", "/workers/"+a.worker+"/restore", `{}`, 200)
	if a.retire() {
		t.Fatal("restoring did not reset the idle period")
	}
}

func TestTemporaryWorkerClockFollowsJobAssignmentAndCompletion(t *testing.T) {
	a := automaticFixture(t, true)
	a.exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
 VALUES(?,'job_fixture','Synthetic work','',?,'active',1,'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z')`, a.project, a.worker)
	a.exec(`UPDATE jobs SET worker_id=? WHERE project_id=? AND id='job_fixture'`, a.starter, a.project)
	if a.retire() {
		t.Fatal("the last open job moving away did not reset the clock")
	}
	a.exec(`UPDATE worker_lifecycles SET idle_since=1 WHERE project_id=? AND worker_id=?`, a.project, a.worker)
	a.exec(`UPDATE jobs SET worker_id=? WHERE project_id=? AND id='job_fixture'`, a.worker, a.project)
	a.exec(`UPDATE jobs SET status='completed' WHERE project_id=? AND id='job_fixture'`, a.project)
	if a.retire() {
		t.Fatal("the last job completing did not reset the clock")
	}
	a.exec(`UPDATE worker_lifecycles SET idle_since=1 WHERE project_id=? AND worker_id=?`, a.project, a.worker)
	a.exec(`UPDATE jobs SET updated_at='2026-01-03T00:00:00Z' WHERE project_id=? AND id='job_fixture'`, a.project)
	if !a.retire() {
		t.Fatal("editing a closed job delayed retirement")
	}
}

func TestWorkerTypeRequiredAndManaged(t *testing.T) {
	a := automaticFixture(t, false)
	for _, body := range []string{`{"name":"Missing"}`, `{"name":"Unexpected","worker_type":"other"}`} {
		refusal := a.call("POST", "/workers", body, 400)
		if refusal["error"].(map[string]any)["message"] != "Choose worker_type temporary or permanent." {
			t.Fatal(refusal)
		}
	}
	worker := a.call("POST", "/workers", `{"name":"New temporary worker","worker_type":"temporary"}`, 200)["id"].(string)
	a.call("POST", "/workers/"+worker+"/type", `{"worker_type":"permanent","expected_worker_type":""}`, 409)
	if got := a.call("GET", "/workers/"+worker, "", 200); got["worker_type"] != "temporary" {
		t.Fatal(got)
	}
	page := a.call("GET", "/workers?view=finished", "", 200)
	if len(page["items"].([]any)) != 2 {
		t.Fatal("typed temporary workers should be finished independent of launch", page)
	}
	a.call("POST", "/workers/"+worker+"/type", `{"worker_type":"permanent","expected_worker_type":"temporary"}`, 200)
	if got := a.call("GET", "/workers/"+worker, "", 200); got["worker_type"] != "permanent" {
		t.Fatal(got)
	}
	// Malformed or stale host evidence cannot cause retirement.
	a.call("POST", "/wake/temporary-workers/"+a.worker+"/retire", `{"host":"desk","target":"wrong","generation":1}`, 400)
}

func TestHeadlessTemporaryRetirementUsesProjectIdleSetting(t *testing.T) {
	a := automaticFixture(t, false)
	mux := http.NewServeMux()
	mux.Handle("/", a.handler)
	opvars.Register(mux, a.store)
	a.handler = mux
	a.call("PUT", "/settings/settings.workers.retirement_idle_seconds", `{"scope":"project","value":"10","expected_revision":0}`, 200)
	a.exec(`UPDATE worker_lifecycles SET idle_since=unixepoch()-11 WHERE project_id=? AND worker_id=?`, a.project, a.worker)
	formerChat := a.call("POST", "/workers", `{"name":"Previously claimed","worker_type":"temporary"}`, 200)["id"].(string)
	a.exec(`UPDATE worker_lifecycles SET idle_since=1,had_chat=1 WHERE project_id=? AND worker_id=?`, a.project, formerChat)
	tooSoon := a.call("POST", "/workers", `{"name":"Just started","worker_type":"temporary"}`, 200)["id"].(string)
	ctx, cancel := context.WithCancel(t.Context())
	done := server.RunTemporaryWorkerRetirement(ctx, a.store, func(err error) {
		t.Error(err)
	})
	defer func() { cancel(); <-done }()
	for deadline := time.Now().Add(3 * time.Second); ; {
		if got := a.call("GET", "/workers/"+a.worker, "", 200); got["retired"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("headless sweep did not retire the worker using the project threshold")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, worker := range []string{formerChat, tooSoon} {
		if got := a.call("GET", "/workers/"+worker, "", 200); got["retired"] == true {
			t.Fatal("headless sweep retired an ineligible worker", got)
		}
	}
}

func TestAutomaticRetirementFallsBackToCoordinator(t *testing.T) {
	a := automaticFixture(t, true)
	a.exec(`UPDATE worker_lifecycles SET started_by='gone' WHERE project_id=? AND worker_id=?`, a.project, a.worker)
	note := a.call("POST", "/notes", `{"worker_id":"`+a.worker+`","phase":"","job_id":"","kind":"reminder","body":"Pending synthetic work"}`, 201)["id"].(string)
	if a.retire() {
		t.Fatal("worker with pending notes retired without a forwarding destination")
	}
	a.call("PUT", "/roles/coordinator", `{"worker_id":"`+a.starter+`","expected_revision":0}`, 200)
	if !a.retire() {
		t.Fatal("active coordinator did not unlock forwarding")
	}
	if moved := a.call("GET", "/notes/"+note, "", 200); moved["worker_id"] != a.starter {
		t.Fatal("pending note did not move to coordinator", moved)
	}
}

// Clients from the previous release reject unknown JSON fields.
func TestWorkerLifecycleReadNegotiation(t *testing.T) {
	a := automaticFixture(t, true)
	legacy := func(path string) map[string]any {
		return require(t, request(a.handler, "GET", a.base+path, a.admin, "", a.starter, ""), 200)
	}
	detail := "/workers/" + a.worker
	if _, exists := legacy(detail)["worker_type"]; exists {
		t.Error("unexpected worker_type in legacy detail")
	}
	if a.call("GET", detail, "", 200)["worker_type"] != "temporary" {
		t.Error("worker type missing from current detail")
	}
	for _, path := range []string{"/workers", "/workers?view=management"} {
		for _, item := range legacy(path)["items"].([]any) {
			if _, exists := item.(map[string]any)["worker_type"]; exists {
				t.Errorf("unexpected worker_type in legacy %s", path)
			}
		}
		found := false
		for _, item := range a.call("GET", path, "", 200)["items"].([]any) {
			row := item.(map[string]any)
			if row["id"] == a.worker && row["worker_type"] == "temporary" {
				found = true
			}
		}
		if !found {
			t.Errorf("worker type missing from %s", path)
		}
	}
	if !a.retire() {
		t.Fatal("fixture worker still active")
	}
	path := detail + "/retirement"
	old := legacy(path)
	if _, exists := old["automatic"]; exists || old["retired"] != true {
		t.Error("legacy retirement shape changed")
	}
	if a.call("GET", path, "", 200)["automatic"] != true {
		t.Error("automatic retirement missing from current response")
	}
}

func TestAutomaticRetirementWaitsForLaunchConfirmation(t *testing.T) {
	a := automaticFixture(t, true)
	a.exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
 VALUES(?,'job_fixture','Synthetic work','',?,'completed',1,'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z')`, a.project, a.worker)
	a.exec(`UPDATE worker_wake_locations SET actor_worker_id=? WHERE project_id=? AND worker_id=?`, a.starter, a.project, a.worker)
	a.exec(`INSERT INTO worker_launches(project_id,id,instance_id,worker_id,job_id,host,kind,state,launch_json,created_unix,chat_id)
 VALUES(?,'launch_fixture',?,?,'job_fixture','desk','codex','claimed','',1,?)`, a.project, a.store.InstanceID(), a.worker, retirementChat)
	a.exec(`INSERT INTO worker_startup_receipts(project_id,launch_id,deadline_unix) VALUES(?,'launch_fixture',1)`, a.project)
	check := func(want bool) {
		t.Helper()
		page := a.call("GET", "/wake/temporary-workers?host=desk", "", 200)
		listed := len(page["items"].([]any)) != 0
		retired := a.retire()
		if listed != want || retired != want {
			t.Fatalf("discovery and admission must both report %t with this launch", want)
		}
	}
	check(false)
	a.exec(`UPDATE worker_launches SET state='started' WHERE project_id=?`, a.project)
	check(false)
	a.exec(`UPDATE worker_startup_receipts SET received_unix=unixepoch() WHERE project_id=?`, a.project)
	check(true)
}
