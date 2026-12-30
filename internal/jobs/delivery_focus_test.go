package jobs_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestDeliveryWaitingJobs(t *testing.T) {
	f := newCommandWaitFixture(t)
	base := f.base + "/jobs"
	first := createBlockedTestJob(t, f.a, base, "Release", "")
	job := createBlockedTestJob(t, f.a, base, "Publish notes", f.worker)
	f.wait(job, "one", 200)
	for i, b := range []map[string]any{
		{"kind": "job", "job_id": first},
		{"kind": "person", "worker_id": f.other, "text": "Approve"},
		{"kind": "text", "text": "Wait for the tide"},
	} {
		progressOK(t, f.a.call("PATCH", base+"/"+job, f.a.admin, fmt.Sprint("extra-wait-", i), map[string]any{"expected_revision": 2 + i, "add_blocker": b}), 200)
	}
	var board struct {
		Jobs struct {
			Items []struct {
				ID    string
				Waits []struct{ Kind, Target, Label string }
			}
		}
	}
	r := f.a.call("GET", f.base+"/delivery?view=cards&collection=jobs", f.a.admin, "", nil)
	progressOK(t, r, 200)
	decodeResponse(t, r, &board)
	got := map[string]string{}
	for _, item := range board.Jobs.Items {
		for _, w := range item.Waits {
			if item.ID != job {
				t.Fatal("unrelated wait")
			}
			got[w.Kind] = w.Target + "/" + w.Label
		}
	}
	if len(got) != 4 || got["job"] != first+"/Release" || !strings.HasPrefix(got["person"], f.other+"/") || got["person"] == f.other+"/" || got["command"] == "" || got["text"] != "/" {
		t.Fatalf("waits: %v", got)
	}
	if strings.Contains(f.a.call("GET", f.base+"/delivery", f.a.admin, "", nil).Body.String(), `"waits":`) {
		t.Fatal("changed default response")
	}
}

func TestDeliveryQuestions(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	path := "/api/v1/projects/" + f.project + "/my-questions?view=delivery"
	for i := range 4 {
		f.ask(f.job(f.builder, "active"), map[string]any{"question": fmt.Sprintf("Choose %d?", i), "for_user": "Sam", "held_step": "Paint", "detail": "Do not send this detail"})
	}
	for _, tc := range []struct {
		who  browser
		want int
	}{{sam, 4}, {kim, 0}} {
		r := f.want(f.browse(tc.who, "GET", path, nil), 200, "")
		var got struct {
			Total int `json:"needs_answer_count"`
			Count int `json:"project_count"`
			Items []struct{ ID, Question, Title string }
		}
		decodeResponse(t, r, &got)
		if got.Total != tc.want || got.Count != tc.want || len(got.Items) != min(tc.want, 3) || strings.Contains(r.Body.String(), "Do not send this detail") {
			t.Fatalf("preview %s", r.Body)
		}
		for i, item := range got.Items {
			if item.ID != f.inbox(tc.who).NeedsAnswer[i].ID || item.Title == "" || item.Question == "" {
				t.Fatalf("wrong preview %+v", item)
			}
		}
	}
	f.want(f.browse(sam, "GET", path+"&question_id=question_other", nil), 400, "invalid_query")
	f.want(f.call("GET", path, f.admin, "", nil), 403, "browser_session_required")
}

// Full Inbox covers all writable projects. The panel always stays local.
func TestDeliveryQuestionsStayInThisProject(t *testing.T) {
	f := newQuestionFixture(t)
	here := f.project
	other := f.createProject("elsewhere", "example/elsewhere")
	user := f.login(f.admin, here)
	f.project = other
	f.token = f.grant(other, "synthetic-delivery-project-agent-1", "read", "write")
	f.asker, f.builder = f.createWorker(other, "asker"), f.createWorker(other, "builder")
	f.ask(f.job(f.builder, "active"), map[string]any{"question": "Elsewhere?", "held_step": "Check elsewhere"})
	r := f.want(f.browse(user, "GET", "/api/v1/projects/"+here+"/my-questions?view=delivery", nil), 200, "")
	if strings.TrimSpace(r.Body.String()) != `{"needs_answer_count":1,"project_count":0,"items":[]}` {
		t.Fatal(r.Body.String())
	}
}
