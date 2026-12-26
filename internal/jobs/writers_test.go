package jobs_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestJobReadShowsWhoWroteTheBrief(t *testing.T) {
	a := setupAPI(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	project := a.createProject("writers", "benhook1013/writers")
	token := a.grant(project, "client-token-writers", "read", "write")
	coordinator, builder, scout := a.createWorker(project, "coordinator"), a.createWorker(project, "builder"), a.createWorker(project, "scout")
	base := "/api/v1/projects/" + project
	if got := a.call(http.MethodPut, base+"/roles/coordinator", a.admin, "coordinator", map[string]any{"expected_revision": 0, "worker_id": coordinator}); got.Code != http.StatusOK {
		t.Fatalf("set coordinator: %d %s", got.Code, got.Body)
	}
	type writer struct {
		Writer   string `json:"writer"`
		WorkerID string `json:"worker_id"`
	}
	type written struct {
		ID             string `json:"id"`
		Revision       int64  `json:"revision"`
		CreatedBy      writer `json:"created_by"`
		InstructionsBy writer `json:"instructions_by"`
	}
	var job written
	check := func(step string, created, instructions writer) {
		t.Helper()
		path := base + "/jobs/" + job.ID
		// Version 1 clients refuse a job whose writer they don't know.
		for _, version := range []string{"", "1"} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("X-FC-Job-Writers", version)
			w := httptest.NewRecorder()
			a.mux.ServeHTTP(w, r)
			if w.Code != http.StatusOK || bytes.Contains(w.Body.Bytes(), []byte(`_by"`)) {
				t.Fatalf("%s: a client asking for version %q got writers: %d %s", step, version, w.Code, w.Body)
			}
		}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-FC-Job-Writers", "2")
		w := httptest.NewRecorder()
		a.mux.ServeHTTP(w, r)
		job = written{}
		decodeResponse(t, w, &job)
		if job.CreatedBy != created || job.InstructionsBy != instructions {
			t.Fatalf("%s: created_by=%+v instructions_by=%+v", step, job.CreatedBy, job.InstructionsBy)
		}
	}
	edit := func(step, worker string, fields map[string]any) {
		t.Helper()
		fields["expected_revision"] = job.Revision
		if got := a.callWorker(http.MethodPatch, base+"/jobs/"+job.ID, token, worker, step, fields); got.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step, got.Code, got.Body)
		}
	}
	create := func(key, worker string) {
		t.Helper()
		got := a.callWorker(http.MethodPost, base+"/jobs", token, worker, key, map[string]any{"title": "Change it", "brief": "Ben approved this.", "worker_id": builder})
		if got.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", got.Code, got.Body)
		}
		decodeResponse(t, got, &job)
	}
	byCoordinator, byScout, unknown := writer{"coordinator", coordinator}, writer{"other_worker", scout}, writer{Writer: "unknown"}

	create("create-coordinator", coordinator)
	check("created by the coordinator", byCoordinator, byCoordinator)
	edit("progress", builder, map[string]any{"progress": map[string]any{"summary": "Started"}})
	check("progress by the assignee", byCoordinator, byCoordinator)
	edit("same-brief", scout, map[string]any{"brief": "Ben approved this.", "title": "Change it now"})
	check("title changed, brief unchanged", byCoordinator, byCoordinator)
	edit("brief", scout, map[string]any{"brief": "Ben approved more."})
	check("brief changed by another worker", byCoordinator, byScout)
	edit("assignee", coordinator, map[string]any{"worker_id": scout})
	check("reassigned by the coordinator", byCoordinator, byScout)
	edit("status", coordinator, map[string]any{"status": "parked"})
	check("parked by the coordinator", byCoordinator, byScout)
	edit("no-worker", "", map[string]any{"brief": "Ben approved all of it."})
	check("brief changed without a worker identity", byCoordinator, unknown)

	create("create-scout", scout)
	check("created by another worker", byScout, byScout)

	// An older build records no brief writer, so the last known one must not
	// vouch for a brief it may have changed.
	edit("known", coordinator, map[string]any{"brief": "Ben approved this today."})
	check("brief rewritten by the coordinator", byScout, byCoordinator)
	if _, err := a.store.DB().Exec(`UPDATE events SET payload_json=json_remove(payload_json,'$.brief_writer_worker_id') WHERE resource_id=? AND revision=?`, job.ID, job.Revision); err != nil {
		t.Fatal(err)
	}
	check("edited by an older build", byScout, unknown)
	edit("older-progress", coordinator, map[string]any{"progress": map[string]any{"summary": "Going"}})
	check("progress after an older build", byScout, unknown)
	edit("older-brief", coordinator, map[string]any{"brief": "Ben approved this again."})
	check("new brief after an older build", byScout, byCoordinator)
}
