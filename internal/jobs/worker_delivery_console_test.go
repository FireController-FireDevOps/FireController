package jobs_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestWorkerDeliveryConsoleExactReadAndBoundedActivity(t *testing.T) {
	a, project, writer, worker, peer, first, second := primaryFixture(t)
	reader := a.grant(project, "worker-console-reader", "read")
	path := "/api/v1/projects/" + project + "/workers/" + worker + "/delivery"
	otherProject := a.createProject("other console project", "synthetic/other-console")
	foreignWorker := a.createWorker(otherProject, "Other project worker")
	foreignReader := a.grant(otherProject, "foreign-console-reader", "read")
	progressOK(t, a.call("PUT", primaryPath(project, worker), writer, "console-focus", primaryRequest(0, first)), http.StatusOK)
	progressOK(t, a.call("PATCH", "/api/v1/projects/"+project+"/jobs/"+second, writer, "console-wait", map[string]any{
		"expected_revision": 1, "worker_id": worker, "status": "blocked",
		"brief": "PRIVATE_JOB_BRIEF", "progress": map[string]any{"blocker": "Waiting for CI", "evidence": []string{"PRIVATE_PROGRESS_EVIDENCE"}},
	}), http.StatusOK)
	progressOK(t, a.call("PATCH", "/api/v1/projects/"+project+"/jobs/"+second, writer, "console-title-only", map[string]any{
		"expected_revision": 2, "title": "Updated blocked title",
	}), http.StatusOK)
	early := a.call(http.MethodGet, path, reader, "", nil)
	progressOK(t, early, http.StatusOK)
	if !strings.Contains(early.Body.String(), "Waiting for CI") || !strings.Contains(early.Body.String(), "Updated blocked title") || !strings.Contains(early.Body.String(), "focus_selected") {
		t.Fatalf("normal exact blocked/focus state missing: %s", early.Body)
	}
	for i := range 13 {
		progressOK(t, a.call("PUT", pausePath(project, worker), writer, fmt.Sprintf("console-pause-%d", i), pauseRequest(int64(i), i%2 == 0, map[bool]string{true: "PRIVATE_PAUSE_REASON"}[i%2 == 0])), http.StatusOK)
		progressOK(t, a.call("POST", "/api/v1/projects/"+project+"/jobs", writer, fmt.Sprintf("console-job-%d", i), map[string]any{
			"title": fmt.Sprintf("fixture work %d", i), "brief": "Fixture", "worker_id": worker,
		}), http.StatusCreated)
	}
	progressOK(t, a.call("POST", "/api/v1/projects/"+project+"/jobs", writer, "console-peer-job", map[string]any{
		"title": "PRIVATE_PEER_TITLE", "brief": "Fixture", "worker_id": peer,
	}), http.StatusCreated)
	retired := a.createWorker(project, "Archived console worker")
	if _, err := a.store.DB().Exec(`INSERT INTO worker_retirements VALUES(?,?, '2026-11-01T00:00:00Z','synthetic-actor')`, project, retired); err != nil {
		t.Fatal(err)
	}
	before := pauseCounts(t, a)
	lookups := a.lookups
	get := a.call(http.MethodGet, path, reader, "", nil)
	progressOK(t, get, http.StatusOK)
	var result struct {
		Project         string            `json:"project_id"`
		Worker          string            `json:"worker_id"`
		Primary         string            `json:"primary_job_id"`
		Paused          bool              `json:"paused"`
		Jobs            []json.RawMessage `json:"jobs"`
		JobsHaveMore    bool              `json:"jobs_have_more"`
		Activity        []json.RawMessage `json:"activity"`
		ActivityHasMore bool              `json:"activity_has_more"`
	}
	decodeResponse(t, get, &result)
	if result.Project != project || result.Worker != worker || result.Primary != first || !result.Paused ||
		len(result.Jobs) != 12 || !result.JobsHaveMore || len(result.Activity) != 12 || !result.ActivityHasMore {
		t.Fatalf("unexpected projected snapshot: %s", get.Body)
	}
	if !strings.Contains(string(result.Jobs[0]), "Waiting for CI") {
		t.Fatalf("relevant blocked work disappeared behind ordinary open work: %s", result.Jobs[0])
	}
	for _, hidden := range []string{"actor_id", "actor_worker", "PRIVATE_", foreignWorker} {
		if strings.Contains(get.Body.String(), hidden) {
			t.Fatalf("snapshot revealed omitted field %q", hidden)
		}
	}
	peerView := a.call(http.MethodGet, strings.Replace(path, worker, peer, 1), reader, "", nil)
	progressOK(t, peerView, http.StatusOK)
	if !strings.Contains(peerView.Body.String(), "PRIVATE_PEER_TITLE") || strings.Contains(peerView.Body.String(), "Waiting for CI") {
		t.Fatal("worker selectors shared job facts")
	}
	if got := a.call(http.MethodGet, path, "", "", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated delivery status %d", got.Code)
	}
	if got := a.call("GET", path, foreignReader, "", nil); got.Code != http.StatusForbidden {
		t.Fatalf("wrong-project credential status %d", got.Code)
	}
	foreignPath := "/api/v1/projects/" + project + "/workers/" + foreignWorker + "/delivery"
	primaryError(t, a.call("GET", foreignPath, reader, "", nil), 404, "worker_not_found")
	primaryError(t, a.call("GET", strings.Replace(path, worker, retired, 1), reader, "", nil), 409, "worker_retired")
	primaryError(t, a.call("GET", path+"?history=all", reader, "", nil), 400, "invalid_query")
	if after := pauseCounts(t, a); !reflect.DeepEqual(before, after) || a.lookups != lookups {
		t.Fatal("read changed receipts or attempted source-provider work")
	}
}

func TestWorkerDeliveryConsoleOrdersFractionalActivityBeforeFinalCutoff(t *testing.T) {
	a, project, writer, worker, _, first, _ := primaryFixture(t)
	path := "/api/v1/projects/" + project + "/workers/" + worker + "/delivery"
	reader := a.grant(project, "console-order-reader", "read")
	progressOK(t, a.call(http.MethodPut, primaryPath(project, worker), writer, "console-order-focus", primaryRequest(0, first)), http.StatusOK)
	for i := range 13 {
		progressOK(t, a.call(http.MethodPut, pausePath(project, worker), writer, fmt.Sprintf("console-order-pause-%d", i), pauseRequest(int64(i), i%2 == 0, "")), http.StatusOK)
	}
	db := a.store.DB()
	for revision := 1; revision <= 13; revision++ {
		at := fmt.Sprintf("2026-12-01T00:00:%02dZ", revision-2)
		if revision == 1 {
			at = "2026-11-30T23:59:59Z"
		}
		if revision == 12 || revision == 10 {
			// Same kind and same exact instant: prefer the larger revision.
			at = "2026-12-01T00:00:10Z"
		}
		if _, err := db.Exec("UPDATE worker_pause_history SET created_at=? WHERE project_id=? AND worker_id=? AND revision=?", at, project, worker, revision); err != nil {
			t.Fatal(err)
		}
	}
	setFocus := func(at string) {
		t.Helper()
		if _, err := db.Exec("UPDATE worker_primary_job_history SET created_at=? WHERE project_id=? AND worker_id=? AND revision=1", at, project, worker); err != nil {
			t.Fatal(err)
		}
	}
	read := func() {
		t.Helper()
		var result struct {
			Activity []struct {
				Kind     string `json:"kind"`
				Revision int64  `json:"revision"`
			} `json:"activity"`
			ActivityHasMore bool `json:"activity_has_more"`
		}
		response := a.call(http.MethodGet, path, reader, "", nil)
		progressOK(t, response, http.StatusOK)
		decodeResponse(t, response, &result)
		if len(result.Activity) != 12 || !result.ActivityHasMore || result.Activity[11].Kind != "focus_selected" {
			t.Fatalf("newest focus lost at merge limit: %s", response.Body)
		}
		if result.Activity[1].Revision != 12 || result.Activity[2].Revision != 10 {
			t.Fatalf("equal-time, same-kind activity ignored revision order: %s", response.Body)
		}
	}
	// A fractional second is newer than the whole-second pause at the cutoff.
	setFocus("2026-12-01T00:00:00.1Z")
	read()
	// For an equal instant, the existing stable kind tie-break puts focus first.
	setFocus("2026-12-01T00:00:00Z")
	read()
}

func TestWorkerDeliveryConsoleRetainsWaitsForAllOpenStatuses(t *testing.T) {
	a, project, writer, worker, _, first, second := primaryFixture(t)
	reader := a.grant(project, "worker-open-waits-reader", "read")
	path := "/api/v1/projects/" + project + "/workers/" + worker + "/delivery"
	create := func(key, title string) string {
		t.Helper()
		response := a.call(http.MethodPost, "/api/v1/projects/"+project+"/jobs", writer, key, map[string]any{
			"title": title, "brief": "Fixture", "worker_id": worker,
		})
		progressOK(t, response, http.StatusCreated)
		var created struct {
			ID string `json:"id"`
		}
		decodeResponse(t, response, &created)
		return created.ID
	}
	parked := create("open-waits-parked", "Parked fixture")
	noWait := create("open-waits-empty", "No wait fixture")
	for _, item := range []struct{ id, status, blocker string }{
		{first, "active", "Waiting for dependency"},
		{second, "blocked", "Review pending"},
		{parked, "parked", strings.Repeat("a", 300)},
	} {
		progressOK(t, a.call(http.MethodPatch, "/api/v1/projects/"+project+"/jobs/"+item.id, writer, "open-wait-"+item.status, map[string]any{
			"expected_revision": 1, "status": item.status, "progress": map[string]any{"blocker": item.blocker},
		}), http.StatusOK)
	}
	response := a.call(http.MethodGet, path, reader, "", nil)
	progressOK(t, response, http.StatusOK)
	type job struct {
		ID        string `json:"id"`
		Blocker   string `json:"blocker"`
		Truncated bool   `json:"blocker_truncated"`
	}
	var snapshot struct {
		Jobs []job `json:"jobs"`
	}
	decodeResponse(t, response, &snapshot)
	if len(snapshot.Jobs) != 4 || snapshot.Jobs[0].ID != second {
		t.Fatalf("blocked-first complete selection changed: %s", response.Body)
	}
	found := make(map[string]job, len(snapshot.Jobs))
	for _, item := range snapshot.Jobs {
		found[item.ID] = item
	}
	for _, want := range []job{
		{first, "Waiting for dependency", false},
		{second, "Review pending", false},
		{parked, strings.Repeat("a", 240), true},
		{noWait, "", false},
	} {
		if found[want.ID] != want {
			t.Fatalf("wrong recorded wait for %s: %+v, want %+v", want.ID, found[want.ID], want)
		}
	}
}
