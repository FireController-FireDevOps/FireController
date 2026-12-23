package jobs_test

import (
	"net/http/httptest"
	"strings"
	"testing"
)

type finishView struct {
	jobValue
	Work *struct {
		State, Reason string
		ApprovedWork  string `json:"approved_work"`
		LastMovedAt   string `json:"last_moved_at"`
	}
	Finish *struct {
		DoneWhen   string `json:"done_when"`
		NeedsCheck bool   `json:"needs_check"`
		Result     *struct {
			Delivered  string
			HowChecked string `json:"how_checked"`
			WorkerID   string `json:"worker_id"`
		}
		Check *struct {
			Matches  bool
			Note     string
			WorkerID string `json:"worker_id"`
		}
		Versions []struct{ Text string } `json:"done_when_versions"`
	}
}

func (f *questionFixture) finish(job string) finishView {
	f.t.Helper()
	path := "/api/v1/projects/" + f.project + "/jobs/" + job
	if plain := f.call("GET", path, f.token, "", nil); strings.Contains(plain.Body.String(), `"finish"`) {
		f.t.Fatal("a client that did not ask got finish")
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer "+f.token)
	r.Header.Set("X-FC-Job-Finish", "1")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	var out finishView
	decodeResponse(f.t, f.want(w, 200, ""), &out)
	return out
}

func (f *questionFixture) edit(job, worker string, status int, code string, body map[string]any) {
	f.t.Helper()
	body["expected_revision"] = f.finish(job).Revision
	f.want(f.agent("PATCH", "/jobs/"+job, worker, body), status, code)
}

func (f *questionFixture) nameUser() {
	f.t.Helper()
	f.want(f.browse(f.login(f.admin, f.project), "POST", "/api/v1/projects/"+f.project+"/question-user", map[string]any{"name": "Sam"}), 200, "")
}

func (f *questionFixture) messages(worker, text string) int {
	f.t.Helper()
	var n int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND body LIKE '%'||?||'%'`, worker, text).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestJobResultAndDoneWhen(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	if v := f.finish(job).Finish; v == nil || v.DoneWhen != "" || v.NeedsCheck || v.Result != nil || len(v.Versions) != 0 {
		t.Fatalf("new job: %+v", v)
	}
	for i, text := range []string{"Original", "2", "3", "4", "5", "6", "7"} {
		f.edit(job, f.builder, 200, "", map[string]any{"done_when": text})
		f.edit(job, f.builder, 200, "", map[string]any{"done_when": text})
		if v := f.finish(job); v.Revision != int64(i+2) {
			t.Fatal("writing the same text again made a revision", v.Revision)
		}
	}
	v := f.finish(job).Finish
	if len(v.Versions) != 6 || v.Versions[0].Text != "7" || v.Versions[5].Text != "Original" {
		t.Fatalf("the original must stay visible: %+v", v.Versions)
	}
	// Without the switch, a job finishes in one edit, with or without a check.
	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "It is live"}})
	if v := f.finish(job); v.Status != "completed" || v.Finish.Result == nil || v.Finish.Result.HowChecked != "" || v.Finish.Result.WorkerID != f.builder {
		t.Fatalf("finished: %+v", v)
	}
	f.edit(job, f.builder, 200, "", map[string]any{"status": "active"})
	if v := f.finish(job); v.Finish.Result != nil || v.Finish.DoneWhen != "7" {
		t.Fatalf("a reopened job kept its old result: %+v", v.Finish)
	}
	for _, body := range []map[string]any{
		{"result": map[string]any{"delivered": " "}},
		{"result": map[string]any{"delivered": strings.Repeat("x", 4097)}},
		{"done_when": strings.Repeat("x", 2001)},
		{"check": map[string]any{"note": "no verdict"}},
		{"check": map[string]any{"matches": true}},
	} {
		f.edit(job, f.builder, 400, "validation_failed", body)
	}
}

func TestJobNeedsACheckByAnotherWorker(t *testing.T) {
	f := newQuestionFixture(t)
	create := map[string]any{"title": "Feature", "worker_id": f.builder, "needs_check": true}
	f.want(f.agent("POST", "/jobs", f.asker, create), 409, "done_when_required")
	create["done_when"] = "People can use it"
	create["status"] = "completed"
	f.want(f.agent("POST", "/jobs", f.asker, create), 409, "check_required")
	delete(create, "status")
	var made receipt
	decodeResponse(t, f.want(f.agent("POST", "/jobs", f.asker, create), 201, ""), &made)
	job := made.ID
	yes := map[string]any{"matches": true, "note": "Opened it and compared each part"}

	f.edit(job, f.builder, 409, "done_when_required", map[string]any{"done_when": ""})
	f.edit(job, f.asker, 409, "result_required", map[string]any{"check": yes})
	f.edit(job, f.builder, 409, "result_required", map[string]any{"status": "completed"})
	f.edit(job, f.builder, 409, "check_needs_other_worker", map[string]any{"needs_check": false})
	result := map[string]any{"delivered": "Built it", "how_checked": "Ran it"}
	f.edit(job, f.builder, 409, "check_required", map[string]any{"status": "completed", "result": result})
	f.edit(job, f.builder, 200, "", map[string]any{"result": result})
	f.edit(job, f.builder, 409, "check_needs_other_worker", map[string]any{"check": yes})

	// A check that differs keeps the job open and tells the builder.
	f.edit(job, f.asker, 200, "", map[string]any{"check": map[string]any{"matches": false, "note": "The button is missing"}})
	if v := f.finish(job); v.Status != "active" || v.Finish.Check == nil || v.Finish.Check.Matches || f.messages(f.builder, "The button is missing") != 1 {
		t.Fatalf("differs: %+v", v)
	}
	f.edit(job, f.builder, 409, "check_required", map[string]any{"status": "completed"})
	f.edit(job, f.builder, 200, "", map[string]any{"result": map[string]any{"delivered": "Added the button"}})
	if v := f.finish(job); v.Finish.Check != nil {
		t.Fatal("a new result kept the old check")
	}

	// Handing the job to the checker doesn't make the builder a checker.
	f.edit(job, f.asker, 200, "", map[string]any{"worker_id": f.asker})
	f.edit(job, f.builder, 409, "check_needs_other_worker", map[string]any{"check": yes})
	f.edit(job, f.asker, 200, "", map[string]any{"check": yes})
	if v := f.finish(job); v.Status != "completed" || !v.Finish.Check.Matches || v.Finish.Check.WorkerID != f.asker {
		t.Fatalf("matches: %+v", v)
	}
	f.edit(job, f.builder, 409, "job_checked", map[string]any{"done_when": "Something easier"})
	f.edit(job, f.builder, 200, "", map[string]any{"status": "active"})
	f.edit(job, f.builder, 409, "result_required", map[string]any{"status": "completed"})
}

func TestResultRecordedForTheAssigneeIsNotTheirsToCheck(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	f.edit(job, f.asker, 200, "", map[string]any{"done_when": "Done", "needs_check": true, "result": map[string]any{"delivered": "Built"}})
	yes := map[string]any{"check": map[string]any{"matches": true, "note": "Same"}}
	f.edit(job, f.builder, 409, "check_needs_other_worker", yes)
	f.edit(job, f.asker, 409, "check_needs_other_worker", yes)
	f.nameUser()
	ask := f.ask(job, map[string]any{"question": "Which?", "held_step": "Pick"})
	third := f.createWorker(f.project, "third")
	f.edit(job, third, 409, "question_unsettled", yes)
	f.want(f.agent("PATCH", "/jobs/"+job+"/questions/"+ask, f.builder, map[string]any{"expected_revision": 1, "action": "withdraw", "text": "Not needed"}), 200, "")
	f.edit(job, third, 200, "", yes)
}

func TestJobSaysWhetherAnyoneIsWorkingOnIt(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	want := func(state, reason, approved string) {
		t.Helper()
		work := f.finish(job).Work
		if work == nil || work.State != state || work.Reason != reason || work.ApprovedWork != approved || work.LastMovedAt == "" {
			t.Fatalf("work = %+v, want %s %s %q", work, state, reason, approved)
		}
		r := httptest.NewRequest("GET", "/api/v1/projects/"+f.project+"/jobs?status=open", nil)
		r.Header.Set("Authorization", "Bearer "+f.token)
		r.Header.Set("X-FC-Job-Finish", "1")
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		var list struct{ Items []finishView }
		decodeResponse(t, f.want(w, 200, ""), &list)
		if len(list.Items) != 1 || list.Items[0].Work == nil || *list.Items[0].Work != *work {
			t.Fatalf("the list disagrees with the job: %+v", list.Items)
		}
	}
	quiet := func() {
		exec(`UPDATE job_wait_clocks SET quiet_since_unix=1`)
		exec(`UPDATE jobs SET created_at='2026-01-01T00:00:00Z'`)
	}
	want("working", "", "")
	f.edit(job, f.asker, 200, "", map[string]any{"approved_work": "Parts 2 and 3"})
	quiet()
	want("nobody", "quiet", "Parts 2 and 3")
	// A title is not work, but an update is.
	f.edit(job, f.builder, 200, "", map[string]any{"title": "Renamed"})
	want("nobody", "quiet", "Parts 2 and 3")
	f.edit(job, f.builder, 200, "", map[string]any{"progress": map[string]any{"summary": "Part 2 done"}})
	want("working", "", "Parts 2 and 3")
	f.edit(job, f.builder, 200, "", map[string]any{"worker_id": ""})
	want("nobody", "unassigned", "Parts 2 and 3")
	f.edit(job, f.builder, 200, "", map[string]any{"status": "parked", "add_blocker": map[string]any{"kind": "text", "text": "Later"}})
	want("nobody", "parked", "Parts 2 and 3")
	f.edit(job, f.builder, 200, "", map[string]any{"status": "active", "worker_id": f.builder})
	want("waiting", "", "Parts 2 and 3")
	f.edit(job, f.builder, 409, "approved_work_left", map[string]any{"status": "completed", "approved_work": "Part 3"})
	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed"})
	if v := f.finish(job); v.Work != nil {
		t.Fatalf("a finished job is still being worked on: %+v", v.Work)
	}
	f.edit(job, f.builder, 200, "", map[string]any{"status": "parked"})
	want("nobody", "parked", "")
}
