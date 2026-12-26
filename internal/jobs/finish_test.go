package jobs_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

type finishView struct {
	jobValue
	Work *struct {
		State, Reason string
		ApprovedWork  string `json:"approved_work"`
		ApprovedBy    string `json:"approved_by"`
		LastMovedAt   string `json:"last_moved_at"`
	}
	Finish *struct {
		DoneWhen   string `json:"done_when"`
		NeedsCheck bool   `json:"needs_check"`
		OffReason  string `json:"check_off_reason"`
		Result     *struct {
			Delivered  string
			HowChecked string `json:"how_checked"`
			WorkerID   string `json:"worker_id"`
		}
		Check *struct {
			Matches    bool
			Note       string
			WorkerID   string `json:"worker_id"`
			SameWorker bool   `json:"same_worker"`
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
	f.want(f.browse(f.login(f.admin, f.project), "POST", "/api/v1/projects/"+f.project+"/my-profile", map[string]any{"name": "Sam"}), 200, "")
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
	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "It is live"}, "what_changed": map[string]any{"size": "none"}})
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

func TestJobNeedsACheckBeforeItFinishes(t *testing.T) {
	f := newQuestionFixture(t)
	create := map[string]any{"title": "Feature", "worker_id": f.builder, "needs_check": true}
	f.want(f.agent("POST", "/jobs", f.asker, create), 409, "done_when_required")
	create["done_when"] = "People can use it"
	create["status"] = "completed"
	f.want(f.agent("POST", "/jobs", f.asker, create), 409, "closing_incomplete")
	delete(create, "status")
	var made receipt
	decodeResponse(t, f.want(f.agent("POST", "/jobs", f.asker, create), 201, ""), &made)
	job := made.ID
	yes := map[string]any{"matches": true, "note": "Opened it and compared each part"}

	f.edit(job, f.builder, 409, "done_when_required", map[string]any{"done_when": ""})
	f.edit(job, f.asker, 409, "result_required", map[string]any{"check": yes})
	f.edit(job, f.builder, 409, "result_required", map[string]any{"status": "completed"})
	f.edit(job, f.builder, 409, "check_off_reason_required", map[string]any{"needs_check": false})
	result := map[string]any{"delivered": "Built it", "how_checked": "Ran it"}
	f.edit(job, f.builder, 409, "check_required", map[string]any{"status": "completed", "result": result})
	f.edit(job, f.builder, 400, "validation_failed", map[string]any{"result": result, "check": yes})
	f.edit(job, f.builder, 409, "closing_incomplete", map[string]any{"result": result})
	f.edit(job, f.builder, 200, "", map[string]any{"result": result, "what_changed": map[string]any{"size": "none"}})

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

	f.edit(job, f.asker, 200, "", map[string]any{"check": yes})
	if v := f.finish(job); v.Status != "completed" || !v.Finish.Check.Matches || v.Finish.Check.WorkerID != f.asker || v.Finish.Check.SameWorker {
		t.Fatalf("matches: %+v", v)
	}
	f.edit(job, f.builder, 409, "job_checked", map[string]any{"done_when": "Something easier"})
	f.edit(job, f.builder, 200, "", map[string]any{"status": "active"})
	f.edit(job, f.builder, 409, "result_required", map[string]any{"status": "completed"})
}

// Chats can share a worker, so the check is allowed and the job says so.
func TestCheckByTheSameWorkerSaysSo(t *testing.T) {
	f := newQuestionFixture(t)
	yes := func() map[string]any {
		return map[string]any{"check": map[string]any{"matches": true, "note": "The review chat compared it"}}
	}
	third := f.createWorker(f.project, "third")
	for _, test := range []struct {
		checker string
		same    bool
	}{{f.asker, true}, {f.builder, true}, {third, false}} {
		job := f.job(f.builder, "active")
		f.edit(job, f.asker, 200, "", map[string]any{"done_when": "Done", "needs_check": true, "result": map[string]any{"delivered": "Built"}, "what_changed": map[string]any{"size": "none"}})
		// Handing the job over doesn't change who built it.
		f.edit(job, f.asker, 200, "", map[string]any{"worker_id": third})
		f.edit(job, test.checker, 200, "", yes())
		detail := ""
		if test.same {
			detail = "same_worker"
		}
		entries := f.log(job, "").Items
		if v := f.finish(job); v.Status != "completed" || v.Finish.Check.SameWorker != test.same {
			t.Fatalf("checked by %s: %+v", test.checker, v.Finish.Check)
		}
		if entries[1].Kind != "check_matches" || entries[1].Detail != detail {
			t.Fatalf("history of a check by %s: %+v", test.checker, entries[:2])
		}
	}
}

func TestSwitchingACheckOffNeedsAReason(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	f.edit(job, f.builder, 200, "", map[string]any{"done_when": "Done", "needs_check": true})
	f.edit(job, f.builder, 400, "validation_failed", map[string]any{"check_off_reason": "Obsolete"})
	f.edit(job, f.builder, 400, "validation_failed", map[string]any{"needs_check": false, "check_off_reason": " "})
	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed", "needs_check": false, "check_off_reason": "Obsolete", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	entries := f.log(job, "").Items
	if v := f.finish(job); v.Status != "completed" || v.Finish.NeedsCheck || v.Finish.OffReason != "Obsolete" || entries[2].Kind != "check_dropped" || entries[2].Body != "Obsolete" {
		t.Fatalf("dropped check: %+v %+v", v.Finish, entries)
	}
}

// An agent must see a refused finish as a refusal, however long the text on the
// job is, and not as a write that may have gone through.
func TestAgentSeesWhyAJobCannotFinish(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	f.edit(job, f.builder, 200, "", map[string]any{"approved_work": strings.Repeat("x", 1000)})
	revision := f.finish(job).Revision
	f.mux.HandleFunc("GET /api/v1/instance", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"instance_id": f.store.InstanceID()})
	})
	server := httptest.NewServer(f.mux)
	defer server.Close()
	c, err := client.NewConnector(t.Context(), profile.Context{Profile: "finish", ServerURL: server.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.builder}, server.URL, f.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	done, result, pick := "completed", client.JobResultInput{Delivered: "Built"}, client.WhatChanged{Size: "none"}
	_, err = c.UpdateJob(t.Context(), "finish-with-approved-work", job, client.UpdateJobRequest{ExpectedRevision: revision, Status: &done, Result: &result, WhatChanged: &pick})
	var refused *client.Error
	if !errors.As(err, &refused) || refused.Code != "approved_work_left" || refused.Status != 409 || !strings.Contains(refused.Action, "ask the builder") {
		t.Fatalf("the refusal reads as %+v", err)
	}
	if v := f.finish(job); v.Status != "active" || v.Revision != revision {
		t.Fatalf("a refused edit changed the job: %+v", v)
	}
}

func TestOpenQuestionStillHoldsACheckedJob(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	f.edit(job, f.builder, 200, "", map[string]any{"done_when": "Done", "needs_check": true, "result": map[string]any{"delivered": "Built"}, "what_changed": map[string]any{"size": "none"}})
	f.nameUser()
	f.ask(job, map[string]any{"question": "Which?", "held_step": "Pick"})
	f.edit(job, f.asker, 409, "question_unsettled", map[string]any{"check": map[string]any{"matches": true, "note": "Same"}})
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
	if by := f.finish(job).Work.ApprovedBy; by != f.asker {
		t.Fatalf("approved work recorded by %q", by)
	}
	f.edit(job, f.builder, 409, "approved_work_left", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	f.edit(job, f.builder, 409, "approved_work_left", map[string]any{"status": "completed", "approved_work": "Part 3", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed", "approved_work": "", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	if v := f.finish(job); v.Work != nil {
		t.Fatalf("a finished job is still being worked on: %+v", v.Work)
	}
	f.edit(job, f.builder, 200, "", map[string]any{"status": "parked"})
	want("nobody", "parked", "")
}
