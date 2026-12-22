package jobs_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

type questionView struct {
	ID, State, Question string
	Revision            int64
	BlockerID           string `json:"blocker_id"`
	HeldStep            string `json:"held_step"`
	WithdrawReason      string `json:"withdraw_reason"`
	ProjectID           string `json:"project_id"`
	EarlierReplies      int    `json:"earlier_replies"`
	Replies             []struct {
		Writer, Name, Body string
		Delivered          bool
	}
}

type questionInbox struct {
	User            *struct{ ID, Name string }
	ProjectUser     *struct{ ID, Name string } `json:"project_user"`
	NeedsAnswer     []questionView             `json:"needs_answer"`
	WaitingForAgent []questionView             `json:"waiting_for_agent"`
	Closed          []questionView
	Elsewhere       int
}

type questionFixture struct {
	*testAPI
	project, token, asker, builder string
	alerts                         *[]bool
	key                            int
}

type browser struct {
	id     string
	cookie *http.Cookie
}

func newQuestionFixture(t *testing.T) *questionFixture {
	alerts := []bool{}
	a := setupAPI(t, jobs.WithBlockerCondition(func(_ context.Context, _ *sql.Tx, _ core.Scope, _ string, opening bool) error {
		alerts = append(alerts, opening)
		return nil
	}))
	f := &questionFixture{testAPI: a, alerts: &alerts, project: a.createProject("questions", "example/questions")}
	f.token = a.grant(f.project, "synthetic-question-agent-token-1234", "read", "write")
	f.asker, f.builder = a.createWorker(f.project, "asker"), a.createWorker(f.project, "builder")
	return f
}

func (f *questionFixture) login(token, project string) browser {
	f.t.Helper()
	digest := sha256.Sum256([]byte(token + project))
	b := browser{id: hex.EncodeToString(digest[:16])}
	r := httptest.NewRequest("POST", "http://localhost/api/v1/projects/"+project+"/browser-session", nil)
	r.SetPathValue("project_id", project)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-FC-Instance", f.store.InstanceID())
	var err error
	if _, b.cookie, err = f.store.CreateBrowserSessionWithProjectSwitching(r, b.id, true); err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f *questionFixture) browse(b browser, method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	encoded, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "http://localhost"+path, bytes.NewReader(encoded))
	r.Header.Set("X-FC-Browser-Session", b.id)
	r.Header.Set("X-FC-Instance", f.store.InstanceID())
	r.AddCookie(b.cookie)
	if method != "GET" {
		f.key++
		r.Header.Set("Idempotency-Key", "browser-"+strings.Repeat("x", f.key))
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f *questionFixture) agent(method, path, worker string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	f.key++
	return f.callWorker(method, "/api/v1/projects/"+f.project+path, f.token, worker, "agent-"+strings.Repeat("x", f.key), body)
}

func (f *questionFixture) want(r *httptest.ResponseRecorder, status int, code string) *httptest.ResponseRecorder {
	f.t.Helper()
	if r.Code != status || code != "" && !strings.Contains(r.Body.String(), `"code":"`+code+`"`) {
		f.t.Fatalf("got %d %s, want %d %s", r.Code, r.Body, status, code)
	}
	return r
}

func (f *questionFixture) job(worker, status string) string {
	f.t.Helper()
	var out receipt
	decodeResponse(f.t, f.want(f.agent("POST", "/jobs", f.asker, map[string]any{"title": "Job", "worker_id": worker, "status": status}), 201, ""), &out)
	return out.ID
}

func (f *questionFixture) ask(job string, body map[string]any) string {
	f.t.Helper()
	var out receipt
	decodeResponse(f.t, f.want(f.agent("POST", "/jobs/"+job+"/questions", f.builder, body), 201, ""), &out)
	return out.ID
}

func (f *questionFixture) question(job, id string) (questionView, jobValue) {
	f.t.Helper()
	path := "/api/v1/projects/" + f.project + "/jobs/" + job
	if plain := f.call("GET", path, f.token, "", nil); strings.Contains(plain.Body.String(), `"questions"`) {
		f.t.Fatal("a client that did not ask got questions")
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer "+f.token)
	r.Header.Set("X-FC-Job-Questions", "1")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	var full struct {
		jobValue
		Questions []questionView
	}
	decodeResponse(f.t, f.want(w, 200, ""), &full)
	for _, q := range full.Questions {
		if q.ID == id {
			return q, full.jobValue
		}
	}
	f.t.Fatalf("job read has no question %s: %s", id, w.Body)
	return questionView{}, jobValue{}
}

func (f *questionFixture) inbox(b browser) questionInbox {
	f.t.Helper()
	var out questionInbox
	decodeResponse(f.t, f.want(f.browse(b, "GET", "/api/v1/projects/"+f.project+"/my-questions", nil), 200, ""), &out)
	return out
}

func (f *questionFixture) answer(b browser, id string, revision int64, field, value string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.browse(b, "POST", "/api/v1/projects/"+f.project+"/my-questions/"+id+"/answers", map[string]any{"project_id": f.project, "expected_revision": revision, field: value})
}

// notices counts what a worker was sent or woken with: messages about any
// question or unblocking, and job.ready events.
func (f *questionFixture) notices(worker string) (messages, ready int) {
	f.t.Helper()
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=?1),
		(SELECT count(*) FROM events WHERE event_type='job.ready' AND json_extract(payload_json,'$.recipient_worker_id')=?1)`, worker).Scan(&messages, &ready); err != nil {
		f.t.Fatal(err)
	}
	return messages, ready
}

func (f *questionFixture) wantNotices(step, worker string, beforeMessages, beforeReady, messages, ready int) {
	f.t.Helper()
	m, r := f.notices(worker)
	if m-beforeMessages != messages || r-beforeReady != ready {
		f.t.Fatalf("%s: worker got %d messages and %d ready events, want %d and %d", step, m-beforeMessages, r-beforeReady, messages, ready)
	}
}

// lastMessage is the newest message a worker was sent.
func (f *questionFixture) lastMessage(worker string) string {
	f.t.Helper()
	var body string
	if err := f.store.DB().QueryRow(`SELECT body FROM inbox_messages WHERE recipient_worker_id=? ORDER BY rowid DESC LIMIT 1`, worker).Scan(&body); err != nil {
		f.t.Fatal(err)
	}
	return body
}

func (f *questionFixture) wantMessage(worker, text string) {
	f.t.Helper()
	if got := f.lastMessage(worker); !strings.Contains(got, text) {
		f.t.Fatalf("message %q does not say %q", got, text)
	}
}

func TestOptionAnswerSettlesQuestionAndWakesOnce(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	path := "/jobs/" + job + "/questions"
	whole := map[string]any{"question": "Which look?", "detail": "Pictures are linked.", "options": []string{"Plain", "Coloured"}, "recommended": "Coloured", "whole_job": true}
	f.want(f.agent("POST", path, f.builder, whole), 409, "no_project_user")

	user := f.login(f.admin, f.project)
	setUser := "/api/v1/projects/" + f.project + "/question-user"
	f.want(f.browse(user, "POST", setUser, map[string]any{}), 400, "validation_failed")
	f.want(f.call("POST", setUser, f.admin, "bearer", map[string]any{"name": "Sam"}), 403, "browser_session_required")
	f.want(f.browse(user, "POST", setUser, map[string]any{"name": "Sam"}), 200, "")

	for _, bad := range []map[string]any{
		{"question": " ", "whole_job": true},
		{"question": "Both?", "whole_job": true, "held_step": "Step"},
		{"question": "Neither?"},
		{"question": "One option?", "whole_job": true, "options": []string{"Only"}},
		{"question": "Bad pick?", "whole_job": true, "options": []string{"A", "B"}, "recommended": "C"},
	} {
		f.want(f.agent("POST", path, f.builder, bad), 400, "validation_failed")
	}
	f.want(f.call("POST", "/api/v1/projects/"+f.project+path, f.token, "no-worker", whole), 400, "worker_required")
	id := f.ask(job, whole)
	q, current := f.question(job, id)
	if q.State != "open" || q.BlockerID == "" || current.Status != "blocked" {
		t.Fatalf("whole-job question: %+v %+v", q, current)
	}
	f.want(f.agent("PATCH", "/jobs/"+job, f.builder, map[string]any{"expected_revision": current.Revision, "clear_blocker": map[string]any{"id": q.BlockerID, "reason": "done"}}), 409, "question_wait")
	f.want(f.agent("PATCH", "/jobs/"+job, f.builder, map[string]any{"expected_revision": current.Revision, "status": "completed"}), 409, "question_unsettled")
	f.want(f.agent("PATCH", path+"/"+id, f.builder, map[string]any{"expected_revision": 1, "action": "accept"}), 409, "question_unanswered")

	if got := f.inbox(user); len(got.NeedsAnswer) != 1 || got.NeedsAnswer[0].ID != id || got.User == nil || got.User.Name != "Sam" {
		t.Fatalf("inbox: %+v", got)
	}
	f.want(f.call("GET", "/api/v1/projects/"+f.project+"/my-questions", f.admin, "", nil), 403, "browser_session_required")
	f.want(f.call("POST", "/api/v1/projects/"+f.project+"/my-questions/"+id+"/answers", f.admin, "bearer-answer", map[string]any{"project_id": f.project, "expected_revision": 1, "option": "Plain"}), 403, "browser_session_required")
	f.want(f.answer(user, id, 2, "option", "Plain"), 409, "question_revision_conflict")
	f.want(f.answer(user, id, 1, "option", "Purple"), 400, "validation_failed")

	messages, ready := f.notices(f.builder)
	f.want(f.answer(user, id, 1, "option", "Plain"), 200, "")
	f.wantNotices("option answer", f.builder, messages, ready, 1, 0)
	f.wantMessage(f.builder, "The whole job was waiting for this. Carry on with it.")
	q, current = f.question(job, id)
	if q.State != "answered" || current.Status != "active" || len(q.Replies) != 1 || q.Replies[0].Name != "Sam" || !q.Replies[0].Delivered {
		t.Fatalf("after the answer: %+v %+v", q, current)
	}
	f.want(f.answer(user, id, 2, "option", "Coloured"), 409, "question_settled")
	if got := f.inbox(user); len(got.NeedsAnswer) != 0 || len(got.Closed) != 1 {
		t.Fatalf("inbox after the answer: %+v", got)
	}
	if len(*f.alerts) != 0 {
		t.Fatalf("a question's own wait alerted the creator: %v", *f.alerts)
	}
	f.want(f.agent("PATCH", "/jobs/"+job, f.builder, map[string]any{"expected_revision": current.Revision, "status": "completed"}), 200, "")
	f.want(f.agent("POST", path, f.builder, whole), 409, "job_completed")
}

func TestTypedReplyWaitsForTheAgent(t *testing.T) {
	f := newQuestionFixture(t)
	user := f.login(f.admin, f.project)
	f.want(f.browse(user, "POST", "/api/v1/projects/"+f.project+"/question-user", map[string]any{"name": "Sam"}), 200, "")
	job := f.job(f.builder, "active")
	step := f.ask(job, map[string]any{"question": "What name?", "held_step": "Rename the page"})
	whole := f.ask(job, map[string]any{"question": "Go on?", "whole_job": true})
	path := "/jobs/" + job + "/questions/"

	messages, ready := f.notices(f.builder)
	f.want(f.answer(user, step, 1, "reply", "Call it Home"), 200, "")
	f.want(f.answer(user, whole, 1, "reply", "Yes, but quietly"), 200, "")
	f.wantNotices("typed replies", f.builder, messages, ready, 2, 0)
	if got := f.inbox(user); len(got.NeedsAnswer) != 0 || len(got.WaitingForAgent) != 2 {
		t.Fatalf("typed replies should wait for the agent: %+v", got)
	}
	if _, current := f.question(job, whole); current.Status != "blocked" {
		t.Fatalf("a typed reply released the job: %+v", current)
	}
	f.want(f.agent("PATCH", path+step, f.builder, map[string]any{"expected_revision": 2, "action": "follow_up"}), 400, "validation_failed")
	f.want(f.agent("PATCH", path+step, f.builder, map[string]any{"expected_revision": 2, "action": "follow_up", "text": "With a capital?"}), 200, "")
	if got := f.inbox(user); len(got.NeedsAnswer) != 1 || len(got.NeedsAnswer[0].Replies) != 2 || got.NeedsAnswer[0].Replies[1].Writer != "worker" {
		t.Fatalf("a follow-up should need an answer again: %+v", got)
	}
	f.want(f.agent("PATCH", path+step, f.builder, map[string]any{"expected_revision": 3, "action": "withdraw"}), 400, "validation_failed")
	f.want(f.agent("PATCH", path+step, f.builder, map[string]any{"expected_revision": 3, "action": "withdraw", "text": "The page is gone"}), 200, "")
	messages, ready = f.notices(f.builder)
	f.want(f.agent("PATCH", path+whole, f.builder, map[string]any{"expected_revision": 2, "action": "accept"}), 200, "")
	f.wantNotices("accepting its own answer", f.builder, messages, ready, 0, 0)
	q, current := f.question(job, whole)
	if q.State != "answered" || current.Status != "active" {
		t.Fatalf("accepted: %+v %+v", q, current)
	}
	if q, _ := f.question(job, step); q.State != "withdrawn" || q.WithdrawReason != "The page is gone" {
		t.Fatalf("withdrawn: %+v", q)
	}
	// Someone else settling it still tells the assignee that the job is ready.
	again := f.ask(job, map[string]any{"question": "Still go on?", "whole_job": true})
	messages, ready = f.notices(f.builder)
	f.want(f.agent("PATCH", path+again, f.asker, map[string]any{"expected_revision": 1, "action": "withdraw", "text": "Not needed"}), 200, "")
	f.wantNotices("withdrawn by another worker", f.builder, messages, ready, 1, 1)
}

func TestAnswerWithNobodyAssignedReachesTheNextAssignee(t *testing.T) {
	f := newQuestionFixture(t)
	user := f.login(f.admin, f.project)
	f.want(f.browse(user, "POST", "/api/v1/projects/"+f.project+"/question-user", map[string]any{"name": "Sam"}), 200, "")
	job := f.job("", "active")
	id := f.ask(job, map[string]any{"question": "Go on?", "options": []string{"Yes", "No"}, "whole_job": true})
	f.want(f.answer(user, id, 1, "option", "Yes"), 200, "")
	if got := f.inbox(user); len(got.WaitingForAgent) != 1 || got.WaitingForAgent[0].Replies[0].Delivered {
		t.Fatalf("an unsent answer should stay visible: %+v", got)
	}
	_, current := f.question(job, id)
	messages, _ := f.notices(f.builder)
	f.want(f.agent("PATCH", "/jobs/"+job, f.asker, map[string]any{"expected_revision": current.Revision, "worker_id": f.builder}), 200, "")
	if after, _ := f.notices(f.builder); after != messages+1 {
		t.Fatalf("the new assignee got %d messages", after-messages)
	}
	if got := f.inbox(user); len(got.WaitingForAgent) != 0 || len(got.Closed) != 1 {
		t.Fatalf("after the handoff: %+v", got)
	}
}

func TestAnswerMessageFitsWhatTheJobCanDo(t *testing.T) {
	f := newQuestionFixture(t)
	user := f.login(f.admin, f.project)
	f.want(f.browse(user, "POST", "/api/v1/projects/"+f.project+"/question-user", map[string]any{"name": "Sam"}), 200, "")
	question := map[string]any{"question": "Go on?", "options": []string{"Yes", "No"}, "whole_job": true}

	waiting := f.job(f.builder, "active")
	first := f.ask(waiting, question)
	second := f.ask(waiting, map[string]any{"question": "And then?", "options": []string{"Yes", "No"}, "whole_job": true})
	f.want(f.answer(user, first, 1, "option", "Yes"), 200, "")
	f.wantMessage(f.builder, "still waits for something else")
	f.want(f.answer(user, second, 1, "option", "Yes"), 200, "")
	f.wantMessage(f.builder, "Carry on with it.")

	parked := f.job(f.builder, "active")
	id := f.ask(parked, question)
	_, current := f.question(parked, id)
	f.want(f.agent("PATCH", "/jobs/"+parked, f.builder, map[string]any{"expected_revision": current.Revision, "status": "parked"}), 200, "")
	f.want(f.answer(user, id, 1, "option", "Yes"), 200, "")
	f.wantMessage(f.builder, "The job is parked")

	// A reply nobody got, followed by a follow-up, isn't an answer yet.
	loose := f.job("", "active")
	id = f.ask(loose, map[string]any{"question": "What name?", "held_step": "Rename the page"})
	f.want(f.answer(user, id, 1, "reply", "Call it Home"), 200, "")
	path := "/jobs/" + loose + "/questions/" + id
	f.want(f.agent("PATCH", path, f.asker, map[string]any{"expected_revision": 2, "action": "follow_up", "text": "With a capital?"}), 200, "")
	_, current = f.question(loose, id)
	f.want(f.agent("PATCH", "/jobs/"+loose, f.asker, map[string]any{"expected_revision": current.Revision, "worker_id": f.builder}), 200, "")
	f.wantMessage(f.builder, "a follow-up was asked since")

	// Reads carry the newest replies and say how many they leave out.
	for revision := int64(3); revision < 9; revision++ {
		f.want(f.answer(user, id, revision, "reply", "Yes"), 200, "")
	}
	if q, _ := f.question(loose, id); len(q.Replies) != 6 || q.EarlierReplies != 2 || q.Replies[5].Body != "Yes" {
		t.Fatalf("a long exchange: %+v", q)
	}
}

func TestQuestionBelongsToItsUserAcrossProjects(t *testing.T) {
	f := newQuestionFixture(t)
	user := f.login(f.admin, f.project)
	setUser := "/api/v1/projects/" + f.project + "/question-user"
	f.want(f.browse(user, "POST", setUser, map[string]any{"name": "Sam"}), 200, "")
	job := f.job(f.builder, "active")
	id := f.ask(job, map[string]any{"question": "Go on?", "held_step": "Go on"})

	other := f.createProject("other", "example/other")
	const phone, stranger = "synthetic-question-phone-token-12345", "synthetic-question-writer-token-1234"
	f.grant(f.project, phone, "read", "write", "manage")
	f.grant(f.project, stranger, "read", "write")
	writer := f.login(stranger, f.project)
	f.want(f.answer(writer, id, 1, "reply", "Hi"), 403, "not_your_question")
	f.want(f.browse(writer, "POST", setUser, map[string]any{"name": "Eve"}), 403, "forbidden")
	second := f.login(phone, f.project)
	if got := f.inbox(second); got.User != nil || got.ProjectUser == nil || len(got.NeedsAnswer) != 0 {
		t.Fatalf("an unlinked login: %+v", got)
	}
	f.want(f.browse(second, "POST", setUser, map[string]any{"same_person": true}), 200, "")
	if got := f.inbox(second); got.User == nil || got.User.Name != "Sam" || len(got.NeedsAnswer) != 1 {
		t.Fatalf("a second login of the same person: %+v", got)
	}

	// The administrator's sign-in on another project lists and answers it too.
	elsewhere := f.login(f.admin, other)
	var out questionInbox
	decodeResponse(t, f.want(f.browse(elsewhere, "GET", "/api/v1/projects/"+other+"/my-questions", nil), 200, ""), &out)
	if len(out.NeedsAnswer) != 1 || out.NeedsAnswer[0].ProjectID != f.project || out.ProjectUser != nil {
		t.Fatalf("inbox from another project: %+v", out)
	}
	// A sign-in that can't open the question's project still counts it.
	const narrow = "synthetic-question-narrow-token-1234"
	f.grant(other, narrow, "read", "write", "manage")
	otherUser := "/api/v1/projects/" + other + "/question-user"
	f.want(f.browse(elsewhere, "POST", otherUser, map[string]any{}), 200, "")
	third := f.login(narrow, other)
	f.want(f.browse(third, "POST", otherUser, map[string]any{"same_person": true}), 200, "")
	out = questionInbox{}
	decodeResponse(t, f.want(f.browse(third, "GET", "/api/v1/projects/"+other+"/my-questions", nil), 200, ""), &out)
	if len(out.NeedsAnswer) != 0 || out.Elsewhere != 1 {
		t.Fatalf("inbox without the question's project: %+v", out)
	}
	answers := "/api/v1/projects/" + other + "/my-questions/" + id + "/answers"
	f.want(f.browse(elsewhere, "POST", answers, map[string]any{"project_id": "project_unknown", "expected_revision": 1, "reply": "Yes"}), 403, "forbidden")
	f.want(f.browse(elsewhere, "POST", answers, map[string]any{"project_id": f.project, "expected_revision": 1, "reply": "Yes"}), 200, "")
	if q, _ := f.question(job, id); q.State != "replied" {
		t.Fatalf("answered from another project: %+v", q)
	}
}
