package jobs_test

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReadyEventLastBlockerNotifiesOnlyAssignedWorker(t *testing.T) {
	for _, name := range []string{"peer", "self"} {
		t.Run(name, func(t *testing.T) { testReadyEventLastBlocker(t, name == "self") })
	}
}

func testReadyEventLastBlocker(t *testing.T, self bool) {
	a, project, token, acting, _ := progressFixture(t)
	assigned := acting
	if !self {
		assigned = a.createWorker(project, "Ready worker")
	}
	other := a.createWorker(project, "Other worker")
	path := "/api/v1/projects/" + project + "/jobs"
	create := func(key, title, status, worker string) string {
		t.Helper()
		body := map[string]any{"title": title, "status": status}
		if worker != "" {
			body["worker_id"] = worker
		}
		r := a.callWorker("POST", path, token, acting, key, body)
		noteOK(t, r, 201)
		var value struct{ ID string }
		if err := json.Unmarshal(r.Body.Bytes(), &value); err != nil || value.ID == "" {
			t.Fatal("missing fixture job", err)
		}
		return value.ID
	}
	blocker := create("create-ready-blocker", "Blocker", "active", "")
	last := create("create-ready-last", "Last blocker", "active", "")
	job := create("create-ready-dependent", "Dependent", "parked", assigned)
	noteOK(t, a.callWorker("PATCH", path+"/"+job, token, acting, "block-ready-dependent", map[string]any{
		"expected_revision": 1, "status": "active", "blocked_by": []string{blocker, last},
	}), 200)
	watch := func(worker string) <-chan struct{} {
		t.Helper()
		hint, release, err := a.store.WatchConnectorWorker("fixture-ready", project, worker)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		return hint
	}
	ready, unrelated := watch(assigned), watch(other)
	body := map[string]any{"expected_revision": 1, "status": "completed"}
	noteOK(t, a.callWorker("PATCH", path+"/"+blocker, token, acting, "complete-first-ready-blocker", body), 200)
	current := a.callWorker("GET", path+"/"+job, token, acting, "", nil)
	noteOK(t, current, 200)
	var dependent struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(current.Body.Bytes(), &dependent); err != nil || dependent.Status != "blocked" {
		t.Fatalf("dependent released with another blocker still open: %q, %v", dependent.Status, err)
	}
	var early int
	if err := a.store.DB().QueryRowContext(t.Context(),
		"SELECT count(*) FROM events WHERE project_id=? AND resource_id=? AND event_type='job.ready'",
		project, job).Scan(&early); err != nil || early != 0 {
		t.Fatalf("first blocker emitted readiness: count=%d, err=%v", early, err)
	}
	noteOK(t, a.callWorker("PATCH", path+"/"+last, token, acting, "release-ready-dependent", body), 200)
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("committed readiness did not hint its worker")
	}
	noteOK(t, a.callWorker("PATCH", path+"/"+last, token, acting, "release-ready-dependent", body), 200)
	select {
	case <-unrelated:
		t.Fatal("readiness hinted an unrelated worker")
	case <-ready:
		t.Fatal("exact receipt replay repeated its readiness hint")
	default:
	}
	var count, revision int64
	var recipient, sender string
	wantSender := acting
	if self {
		wantSender = ""
	}
	if err := a.store.DB().QueryRowContext(t.Context(),
		"SELECT count(*),coalesce(min(revision),0),coalesce(min(json_extract(payload_json,'$.recipient_worker_id')),''),coalesce(min(json_extract(payload_json,'$.sender_worker_id')),'') FROM events WHERE project_id=? AND resource_id=? AND event_type='job.ready'",
		project, job).Scan(&count, &revision, &recipient, &sender); err != nil || count != 1 || revision != 3 || recipient != assigned || sender != wantSender {
		t.Fatalf("unexpected exact readiness row: count=%d revision=%d recipient=%q sender=%q err=%v", count, revision, recipient, sender, err)
	}
}
