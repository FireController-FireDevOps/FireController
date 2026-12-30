package jobs_test

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type answerRow struct {
	QuestionID    string `json:"question_id"`
	JobID         string `json:"job_id"`
	JobTitle      string `json:"job_title"`
	State         string
	Question      string
	FollowUp      string `json:"follow_up"`
	Recommended   string
	UserName      string `json:"user_name"`
	Answer        string
	AnsweredAt    string `json:"answered_at"`
	AsRecommended *bool  `json:"as_recommended"`
}

type answerPage struct {
	Items   []answerRow
	Cursor  string
	HasMore bool `json:"has_more"`
}

func (f *questionFixture) listed(query url.Values) answerPage {
	f.t.Helper()
	var out answerPage
	decodeResponse(f.t, f.want(f.agent("GET", "/job-questions?"+query.Encode(), "", nil), 200, ""), &out)
	return out
}

// wantRows checks the rows, newest first, each as "question|follow-up|who|answer|state|as recommended".
func (f *questionFixture) wantRows(step string, query url.Values, want ...string) {
	f.t.Helper()
	got := []string{}
	for _, row := range f.listed(query).Items {
		agreed := "-"
		if row.AsRecommended != nil {
			agreed = fmt.Sprint(*row.AsRecommended)
		}
		got = append(got, strings.Join([]string{row.Question, row.FollowUp, row.UserName, row.Answer, row.State, agreed}, "|"))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		f.t.Fatalf("%s:\n%s\nwant:\n%s", step, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestQuestionListHasEveryAnswer(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	job, other := f.job(f.builder, "active"), f.job(f.builder, "active")
	settle := func(job, id string, revision int, body map[string]any) {
		t.Helper()
		body["expected_revision"] = revision
		f.want(f.agent("PATCH", "/jobs/"+job+"/questions/"+id, f.builder, body), 200, "")
	}

	look := f.ask(job, map[string]any{"question": "Look?", "options": []string{"Plain", "Coloured"}, "recommended": "Coloured", "held_step": "Paint"})
	f.want(f.answer(sam, look, 1, "option", "Coloured"), 200, "")
	name := f.ask(job, map[string]any{"question": "Name?", "options": []string{"Home", "Start"}, "recommended": "Home", "held_step": "Rename"})
	f.want(f.answer(sam, name, 1, "reply", "The first"), 200, "")
	settle(job, name, 2, map[string]any{"action": "follow_up", "text": "Home, then?"})
	f.wantRows("a follow-up waits", nil,
		"Name?|Home, then?|Sam||open|-", "Name?||Sam|The first|open|false", "Look?||Sam|Coloured|answered|true")
	f.want(f.answer(sam, name, 3, "reply", "Yes"), 200, "")
	// Kim gets it after Sam answered; Sam's answers stay Sam's.
	settle(job, name, 4, map[string]any{"action": "send_to", "for_user": "Kim"})
	f.wantRows("sent to Kim", url.Values{"state": {"open"}},
		"Name?|Home, then?|Kim||open|-", "Name?|Home, then?|Sam|Yes|open|false", "Name?||Sam|The first|open|false")
	f.want(f.answer(kim, name, 5, "option", "Home"), 200, "")
	size := f.ask(other, map[string]any{"question": "Size?", "held_step": "Resize"})
	settle(other, size, 1, map[string]any{"action": "withdraw", "text": "Not needed"})
	since := time.Now().UTC().Format(time.RFC3339Nano)
	f.ask(other, map[string]any{"question": "Speed?", "held_step": "Go"})

	kims, sams := "Name?|Home, then?|Kim|Home|answered|true", []string{"Name?|Home, then?|Sam|Yes|answered|false", "Name?||Sam|The first|answered|false", "Look?||Sam|Coloured|answered|true"}
	f.wantRows("everything", nil, append([]string{"Speed?||||open|-", "Size?||||withdrawn|-", kims}, sams...)...)
	f.wantRows("Sam's", url.Values{"person": {"sam"}}, sams...)
	f.wantRows("Kim's", url.Values{"person": {"Kim"}}, kims)
	f.wantRows("one job", url.Values{"job_id": {other}}, "Speed?||||open|-", "Size?||||withdrawn|-")
	f.wantRows("since", url.Values{"since": {since}}, "Speed?||||open|-")
	f.wantRows("withdrawn", url.Values{"state": {"withdrawn"}}, "Size?||||withdrawn|-")

	// Finished jobs stay in it, and pages neither repeat nor skip, also at equal times.
	if _, err := f.store.DB().Exec(`UPDATE jobs SET status='completed' WHERE id=?`, job); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`UPDATE job_question_replies SET created_at='2026-12-30T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	whole := f.listed(nil)
	query, paged := url.Values{"limit": {"1"}}, []answerRow{}
	for range 10 {
		page := f.listed(query)
		paged = append(paged, page.Items...)
		if !page.HasMore {
			break
		}
		query.Set("cursor", page.Cursor)
	}
	if len(whole.Items) != 6 || fmt.Sprint(rowTexts(paged)) != fmt.Sprint(rowTexts(whole.Items)) {
		t.Fatalf("pages: %v, want %v", rowTexts(paged), rowTexts(whole.Items))
	}
	query.Set("state", "open")
	f.want(f.agent("GET", "/job-questions?"+query.Encode(), "", nil), 400, "validation_failed")

	// Someone who has left still answered. A name nobody has is not an empty list.
	if _, err := f.store.DB().Exec(`DELETE FROM user_logins WHERE user_id=(SELECT id FROM users WHERE name='Kim')`); err != nil {
		t.Fatal(err)
	}
	if got := f.listed(url.Values{"person": {"Kim"}}); len(got.Items) != 1 {
		t.Fatalf("Kim left: %+v", got)
	}
	for query, code := range map[string]string{"person=Robin": "person_not_on_project", "state=settled": "validation_failed", "since=yesterday": "validation_failed", "job_id=job_none": "not_found", "who=Sam": "invalid_query"} {
		if r := f.agent("GET", "/job-questions?"+query, "", nil); r.Code < 400 || !strings.Contains(r.Body.String(), code) {
			t.Errorf("%s: %d %s, want %s", query, r.Code, r.Body, code)
		}
	}
}

func rowTexts(rows []answerRow) []string {
	out := []string{}
	for _, row := range rows {
		out = append(out, row.Question+"/"+row.Answer)
	}
	return out
}

func TestQuestionListNeedsReadAndKeepsLongTexts(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	id := f.ask(job, map[string]any{"question": "Go?", "detail": strings.Repeat("<", 4096), "held_step": "Go"})
	path := "/api/v1/projects/" + f.project + "/job-questions"
	const reader = "synthetic-question-reader-token-1234"
	f.grant(f.project, reader, "read")
	f.want(f.call("GET", path, reader, "", nil), 200, "")
	const stranger = "synthetic-question-stranger-token-12"
	f.grant(f.createProject("elsewhere", "example/elsewhere"), stranger, "read", "write")
	if r := f.call("GET", path, stranger, "", nil); r.Code < 400 {
		t.Fatalf("another project's login read it: %s", r.Body)
	}
	if r := f.serve(httptest.NewRequest("GET", path, nil)); r.Code < 400 {
		t.Fatalf("nobody signed in read it: %s", r.Body)
	}

	// Long texts end a page early instead of being cut.
	if _, err := f.store.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<60)
		INSERT INTO job_questions(project_id,id,job_id,worker_id,actor_id,question,detail,options_json,recommended,held_step,blocker_id,state,revision,created_at,updated_at)
		SELECT q.project_id,q.id||'_'||i,q.job_id,q.worker_id,q.actor_id,'Copy '||i,q.detail,q.options_json,q.recommended,q.held_step,q.blocker_id,'withdrawn',1,q.created_at,q.updated_at FROM job_questions q,n WHERE q.id=?`, id); err != nil {
		t.Fatal(err)
	}
	seen, query := map[string]bool{}, url.Values{"limit": {"100"}}
	for range 20 {
		r := f.agent("GET", "/job-questions?"+query.Encode(), "", nil)
		if r.Body.Len() > 300<<10 {
			t.Fatalf("a page is %d bytes", r.Body.Len())
		}
		var page answerPage
		decodeResponse(t, f.want(r, 200, ""), &page)
		for _, row := range page.Items {
			seen[row.QuestionID] = true
		}
		if !page.HasMore {
			break
		}
		query.Set("cursor", page.Cursor)
	}
	if len(seen) != 61 {
		t.Fatalf("pages held %d questions, want 61", len(seen))
	}
}

func TestInboxHistoryGoesBackToTheFirstQuestion(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	job := f.job(f.builder, "active")
	id := f.ask(job, map[string]any{"question": "Look?", "options": []string{"Plain", "Coloured"}, "held_step": "Paint"})
	f.want(f.answer(sam, id, 1, "reply", "Plain, please"), 200, "")
	patch := func(revision int, body map[string]any) {
		t.Helper()
		body["expected_revision"] = revision
		f.want(f.agent("PATCH", "/jobs/"+job+"/questions/"+id, f.builder, body), 200, "")
	}
	patch(2, map[string]any{"action": "send_to", "for_user": "Kim"})
	f.want(f.answer(kim, id, 3, "option", "Coloured"), 200, "")
	// Both answered it, so both find it, and it is with Kim only while it is open.
	f.wantInbox("Sam, after Kim settled it", sam, 0, 0, 1)
	f.wantInbox("Kim", kim, 0, 0, 1)

	if _, err := f.store.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<70)
		INSERT INTO job_questions(project_id,id,job_id,worker_id,actor_id,user_id,question,detail,options_json,recommended,held_step,blocker_id,state,revision,created_at,updated_at)
		SELECT q.project_id,q.id||'_'||i,q.job_id,q.worker_id,q.actor_id,(SELECT id FROM users WHERE name='Kim'),'Copy '||i,'','[]','','Step','','withdrawn',1,q.created_at,'2026-12-01T00:00:00Z' FROM job_questions q,n WHERE q.id=?`, id); err != nil {
		t.Fatal(err)
	}
	history := func(b browser, cursor string) (page struct {
		Items   []questionView
		Cursor  string
		HasMore bool `json:"has_more"`
	}) {
		t.Helper()
		query := url.Values{"view": {"history"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		decodeResponse(t, f.want(f.browse(b, "GET", "/api/v1/projects/"+f.project+"/my-questions?"+query.Encode(), nil), 200, ""), &page)
		return page
	}
	first := history(kim, "")
	second := history(kim, first.Cursor)
	seen := map[string]bool{}
	for _, q := range append(first.Items, second.Items...) {
		seen[q.ID] = true
	}
	if len(first.Items) != 50 || first.Items[0].ID != id || !first.HasMore || len(second.Items) != 21 || second.HasMore || second.Cursor != "" || len(seen) != 71 {
		t.Fatalf("history: %d then %d, %d different", len(first.Items), len(second.Items), len(seen))
	}
	if got := history(sam, ""); len(got.Items) != 1 || got.HasMore {
		t.Fatalf("Sam sees questions that were for Kim: %+v", got)
	}
	base := "/api/v1/projects/" + f.project + "/my-questions?"
	f.want(f.browse(sam, "GET", base+"view=history&cursor="+url.QueryEscape(first.Cursor), nil), 400, "validation_failed")
	f.want(f.browse(kim, "GET", base+"cursor="+url.QueryEscape(first.Cursor), nil), 400, "invalid_query")
	f.want(f.call("GET", base+"view=history", f.token, "", nil), 403, "browser_session_required")
}
