package jobs_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

const (
	samLogin = "synthetic-people-sam-login-token-1234"
	kimLogin = "synthetic-people-kim-login-token-1234"
)

// person signs somebody in, who then changes their name.
func (f *questionFixture) person(token, name string) browser {
	f.t.Helper()
	f.grant(f.project, token, "read", "write")
	b := f.login(token, f.project)
	f.want(f.browse(b, "POST", "/api/v1/projects/"+f.project+"/my-profile", map[string]any{"name": name}), 200, "")
	return b
}

func (f *questionFixture) wantInbox(step string, b browser, needs, waiting, closed int) {
	f.t.Helper()
	got := f.inbox(b)
	if len(got.NeedsAnswer) != needs || got.Count != needs || len(got.WaitingForAgent) != waiting || len(got.Closed) != closed {
		f.t.Fatalf("%s: inbox has %d (counted %d), %d and %d questions, want %d, %d and %d", step, len(got.NeedsAnswer), got.Count, len(got.WaitingForAgent), len(got.Closed), needs, waiting, closed)
	}
}

func (f *questionFixture) people() []string {
	f.t.Helper()
	var out struct{ Items []struct{ ID, Name string } }
	decodeResponse(f.t, f.want(f.agent("GET", "/people", "", nil), 200, ""), &out)
	names := []string{}
	for _, person := range out.Items {
		names = append(names, person.Name)
	}
	return names
}

// Agents open the website too, to look at pages, so reading it makes nobody.
func TestOnlyActingMakesAPerson(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	// Asked before anybody is on the project: it waits for whoever comes.
	id := f.ask(job, map[string]any{"question": "Go on?", "held_step": "Go on"})
	f.grant(f.project, samLogin, "read", "write")
	if _, err := f.store.DB().Exec(`INSERT INTO credential_labels(credential_id,label,updated_at,actor_id) SELECT id,'Login on the PC','2026-12-24T00:00:00Z','' FROM credentials WHERE principal_id NOT IN (SELECT principal_id FROM credentials WHERE is_admin=1)`); err != nil {
		t.Fatal(err)
	}
	first, second := f.login(samLogin, f.project), f.login(samLogin, f.project)
	got := f.inbox(first)
	if got.User != nil || !got.NeedsName || len(got.NeedsAnswer) != 1 || got.NeedsAnswer[0].ID != id || got.Count != 1 {
		t.Fatalf("a new sign-in: %+v", got)
	}
	if people := f.people(); len(people) != 0 {
		t.Fatalf("reading made a person: %v", people)
	}

	// Two devices of one login act at once, and are one person.
	profile := "/api/v1/projects/" + f.project + "/my-profile"
	done := make(chan int, 2)
	for i, device := range []browser{first, second} {
		go func() { done <- f.browseAs(device, fmt.Sprintf("name-%d", i), profile, map[string]any{"name": "Sam"}) }()
	}
	if a, b := <-done, <-done; a != http.StatusOK || b != http.StatusOK {
		t.Fatalf("naming on two devices: %d and %d", a, b)
	}
	if got := f.inbox(second); got.User == nil || got.User.Name != "Sam" || got.NeedsName {
		t.Fatalf("named: %+v", got)
	}

	// Answering makes a person too, with a plain name until they give theirs.
	f.grant(f.project, kimLogin, "read", "write")
	kim := f.login(kimLogin, f.project)
	f.want(f.answer(kim, id, 1, "reply", "Yes"), 200, "")
	if got := f.inbox(kim); got.User == nil || got.User.Name != "User 1" || !got.NeedsName || len(got.WaitingForAgent) != 1 {
		t.Fatalf("answered before giving a name: %+v", got)
	}
	f.want(f.browse(kim, "POST", profile, map[string]any{"name": "sam"}), 409, "name_taken")
	f.want(f.browse(kim, "POST", profile, map[string]any{"name": "Kim"}), 200, "")
	if people := f.people(); strings.Join(people, ",") != "Kim,Sam" {
		t.Fatalf("people: %v", people)
	}
	// People used to start with their login's label, and are asked as well.
	if _, err := f.store.DB().Exec(`UPDATE users SET name='Login on the PC' WHERE name='Sam'`); err != nil {
		t.Fatal(err)
	}
	if got := f.inbox(first); !got.NeedsName {
		t.Fatalf("a login's label counts as a name: %+v", got)
	}
	// Someone who can only read is not on the project, and is asked nothing.
	const reader = "synthetic-people-reader-login-token-1"
	f.grant(f.project, reader, "read")
	f.wantInbox("a reader", f.login(reader, f.project), 0, 0, 0)
	if got := f.people(); len(got) != 2 {
		t.Fatalf("people: %v", got)
	}
}

func TestFirstPersonToAnswerKeepsASharedQuestion(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	job := f.job(f.builder, "active")
	picked := f.ask(job, map[string]any{"question": "Which look?", "options": []string{"Plain", "Coloured"}, "held_step": "Paint"})
	typed := f.ask(job, map[string]any{"question": "What name?", "held_step": "Rename"})
	f.wantInbox("both asked", sam, 2, 0, 0)
	f.wantInbox("both asked", kim, 2, 0, 0)

	// Both answer at once: exactly one counts and the agent hears once.
	messages, ready := f.notices(f.builder)
	codes := make(chan int, 2)
	bodies := map[string]browser{"Plain": sam, "Coloured": kim}
	for option, who := range bodies {
		f.key++
		key := f.key
		go func() {
			codes <- f.browseAs(who, fmt.Sprintf("race-%d", key), "/api/v1/projects/"+f.project+"/my-questions/"+picked+"/answers", map[string]any{"project_id": f.project, "expected_revision": 1, "option": option})
		}()
	}
	if a, b := <-codes, <-codes; a+b != http.StatusOK+http.StatusConflict {
		t.Fatalf("both answering at once: %d and %d", a, b)
	}
	f.wantNotices("both answering at once", f.builder, messages, ready, 1, 0)

	f.want(f.answer(kim, typed, 1, "reply", "Home"), 200, "")
	f.wantMessage(f.builder, "Kim answered a question")
	if got := f.inbox(sam); len(got.NeedsAnswer) != 0 || len(got.WaitingForAgent) != 0 {
		t.Fatalf("a question Kim answered is still with Sam: %+v", got)
	}
	f.want(f.answer(sam, typed, 2, "reply", "House"), 403, "not_your_question")
	path := "/jobs/" + job + "/questions/" + typed
	f.want(f.agent("PATCH", path, f.builder, map[string]any{"expected_revision": 2, "action": "follow_up", "text": "With a capital?"}), 200, "")
	if got := f.inbox(kim); len(got.NeedsAnswer) != 1 || got.NeedsAnswer[0].UserName != "Kim" {
		t.Fatalf("the follow-up is not with Kim: %+v", got)
	}
	f.want(f.answer(sam, typed, 3, "reply", "Yes"), 403, "not_your_question")
}

func TestQuestionGoesToWhoeverAskedForTheJob(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	create := map[string]any{"title": "Job", "worker_id": f.builder, "status": "active", "asked_by": "Robin"}
	f.want(f.agent("POST", "/jobs", f.asker, create), 409, "person_not_on_project")
	create["asked_by"] = "kim"
	var made receipt
	decodeResponse(t, f.want(f.agent("POST", "/jobs", f.asker, create), 201, ""), &made)
	askedBy := func() string {
		t.Helper()
		r := f.request("GET", "/api/v1/projects/"+f.project+"/jobs/"+made.ID)
		r.Header.Set("X-FC-Job-People", "1")
		var out struct {
			AskedBy *struct{ Name string } `json:"asked_by"`
		}
		decodeResponse(t, f.want(f.serve(r), 200, ""), &out)
		if out.AskedBy == nil {
			return ""
		}
		return out.AskedBy.Name
	}
	if got := askedBy(); got != "Kim" {
		t.Fatalf("asked by %q", got)
	}
	plain := f.call("GET", "/api/v1/projects/"+f.project+"/jobs/"+made.ID, f.token, "", nil)
	if strings.Contains(plain.Body.String(), "asked_by") {
		t.Fatal("a client that did not ask got asked_by")
	}
	path := "/jobs/" + made.ID + "/questions"
	hers := f.ask(made.ID, map[string]any{"question": "Which look?", "held_step": "Paint"})
	f.wantInbox("asked by Kim", kim, 1, 0, 0)
	f.wantInbox("asked by Kim", sam, 0, 0, 0)
	f.want(f.answer(sam, hers, 1, "reply", "Plain"), 403, "not_your_question")

	// The agent can name somebody else, or everyone.
	f.want(f.agent("POST", path, f.builder, map[string]any{"question": "Who?", "held_step": "Ask", "for_user": "Robin"}), 409, "person_not_on_project")
	f.ask(made.ID, map[string]any{"question": "Sam's call?", "held_step": "Order", "for_user": "Sam"})
	f.ask(made.ID, map[string]any{"question": "Anyone?", "held_step": "Post", "for_user": "everyone"})
	f.wantInbox("named", sam, 2, 0, 0)
	f.wantInbox("named", kim, 2, 0, 0)

	// Sending a question on makes it new for its next person.
	f.want(f.agent("PATCH", path+"/"+hers, f.builder, map[string]any{"expected_revision": 1, "action": "send_to"}), 400, "validation_failed")
	f.want(f.agent("PATCH", path+"/"+hers, f.builder, map[string]any{"expected_revision": 1, "action": "send_to", "for_user": "Sam"}), 200, "")
	f.wantInbox("sent on", kim, 1, 0, 0)
	f.want(f.answer(sam, hers, 2, "reply", "Plain"), 200, "")
	for people, want := range map[string]bool{"": false, "1": true} {
		r := f.request("GET", "/api/v1/projects/"+f.project+"/jobs/"+made.ID)
		r.Header.Set("X-FC-Job-Questions", "1")
		r.Header.Set("X-FC-Job-People", people)
		if got := strings.Contains(f.want(f.serve(r), 200, "").Body.String(), `"user_id":"`+f.inbox(sam).User.ID+`"`); got != want {
			t.Fatalf("job people %q: who wrote the reply is there: %v", people, got)
		}
	}
	f.want(f.agent("PATCH", path+"/"+hers, f.builder, map[string]any{"expected_revision": 3, "action": "send_to", "for_user": "everyone"}), 200, "")
	f.wantInbox("for everyone again", kim, 2, 0, 0)

	// A name that could be two people is refused; an ID never is.
	if _, err := f.store.DB().Exec(`UPDATE users SET name='sam' WHERE name='Kim'`); err != nil {
		t.Fatal(err)
	}
	ask := map[string]any{"question": "Which Sam?", "held_step": "Ask", "for_user": "Sam"}
	f.want(f.agent("POST", path, f.builder, ask), 409, "person_unclear")
	ask["for_user"] = f.inbox(sam).User.ID
	f.want(f.agent("POST", path, f.builder, ask), 201, "")
	if got := f.inbox(sam).NeedsAnswer; !slices.ContainsFunc(got, func(q questionView) bool { return q.Question == "Which Sam?" }) {
		t.Fatalf("Sam was not asked: %+v", got)
	}
	if _, err := f.store.DB().Exec(`UPDATE users SET name='Kim' WHERE name='sam'`); err != nil {
		t.Fatal(err)
	}

	revision := f.finish(made.ID).Revision
	f.want(f.agent("PATCH", "/jobs/"+made.ID, f.builder, map[string]any{"expected_revision": revision, "asked_by": ""}), 200, "")
	if got := askedBy(); got != "" {
		t.Fatalf("cleared, but asked by %q", got)
	}
}

func TestLosingAccessTellsTheAgentOnce(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	pusher := jobs.NewQuestionPusher(f.store, nil, func(err error) { t.Error(err) })
	job := f.job(f.builder, "active")
	id := f.ask(job, map[string]any{"question": "Which look?", "held_step": "Paint", "for_user": "Kim"})
	f.ask(job, map[string]any{"question": "Anyone?", "held_step": "Post"})
	access := func(value int) {
		t.Helper()
		if _, err := f.store.DB().Exec(`UPDATE grants SET can_write=? WHERE credential_id=(SELECT c.id FROM credentials c JOIN user_logins l ON l.principal_id=c.principal_id JOIN users u ON u.id=l.user_id WHERE u.name='Kim')`, value); err != nil {
			t.Fatal(err)
		}
	}
	tell := func(step string, messages int) {
		t.Helper()
		before, ready := f.notices(f.builder)
		for range 2 {
			if err := pusher.TellAway(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		f.wantNotices(step, f.builder, before, ready, messages, 0)
	}
	tell("nothing lost", 0)
	access(0)
	tell("Kim lost access", 1)
	f.wantMessage(f.builder, "Kim can no longer change this project")
	f.wantInbox("Kim's question isn't handed to Sam", sam, 1, 0, 0)
	f.wantInbox("without access", kim, 0, 0, 0)
	if got := f.people(); len(got) != 1 || got[0] != "Sam" {
		t.Fatalf("people: %v", got)
	}
	path := "/jobs/" + job + "/questions/" + id
	f.want(f.agent("PATCH", path, f.builder, map[string]any{"expected_revision": 1, "action": "follow_up", "text": "Still there?"}), 409, "")
	access(1)
	tell("Kim is back", 0)
	access(0)
	f.want(f.agent("PATCH", path, f.builder, map[string]any{"expected_revision": 1, "action": "send_to", "for_user": "Sam"}), 200, "")
	tell("sent to Sam first", 0)
	f.wantInbox("sent to Sam", sam, 2, 0, 0)

	// A question about work Kim asked for stays Kim's, and each loss is told.
	access(1)
	hers := f.job(f.builder, "active")
	f.edit(hers, f.builder, 200, "", map[string]any{"asked_by": "Kim"})
	access(0)
	f.ask(hers, map[string]any{"question": "Which colour?", "held_step": "Colour"})
	f.wantInbox("not Sam's to decide", sam, 2, 0, 0)
	tell("asked while Kim was away", 1)
	access(1)
	tell("Kim is back again", 0)
	f.wantInbox("Kim can answer", kim, 2, 0, 0)
	access(0)
	tell("lost a second time", 1)

	// With nobody left to tell, it waits for the job's next agent.
	access(1)
	tell("Kim is back a third time", 0)
	keep, gone := f.builder, f.createWorker(f.project, "gone")
	f.edit(hers, f.asker, 200, "", map[string]any{"worker_id": gone})
	f.builder = gone
	f.ask(hers, map[string]any{"question": "Which size?", "held_step": "Size", "for_user": "Kim"})
	f.builder = keep
	f.edit(hers, f.asker, 200, "", map[string]any{"worker_id": "", "status": "parked"})
	if _, err := f.store.DB().Exec(`INSERT INTO worker_retirements(project_id,worker_id,retired_at,actor_id) VALUES(?,?,'2026-12-24T00:00:00Z','x')`, f.project, gone); err != nil {
		t.Fatal(err)
	}
	access(0)
	// The older question was asked by an agent that is still here.
	tell("only the older question has someone to tell", 1)
	f.edit(hers, f.asker, 200, "", map[string]any{"worker_id": f.asker, "status": "active"})
	if err := pusher.TellAway(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.wantMessage(f.asker, "Which size?")
}

func TestInboxCoversMoreProjectsThanTheSwitcher(t *testing.T) {
	f := newQuestionFixture(t)
	last := ""
	for n := range 10 {
		last = f.createProject(fmt.Sprintf("extra-%d", n), fmt.Sprintf("example/extra-%d", n))
	}
	user := f.login(f.admin, f.project)
	here := f.project
	f.project = last
	f.token = f.grant(last, "synthetic-people-last-project-agent-1", "read", "write")
	f.asker, f.builder = f.createWorker(last, "asker"), f.createWorker(last, "builder")
	id := f.ask(f.job(f.builder, "active"), map[string]any{"question": "Go on?", "held_step": "Go on"})
	f.project = here
	got := f.inbox(user)
	if got.Count != 1 || len(got.NeedsAnswer) != 1 || got.NeedsAnswer[0].ProjectID != last {
		t.Fatalf("inbox: %+v", got)
	}
	answers := "/api/v1/projects/" + here + "/my-questions/" + id + "/answers"
	f.want(f.browse(user, "POST", answers, map[string]any{"project_id": "project_unknown", "expected_revision": 1, "reply": "Yes"}), 403, "forbidden")
	f.want(f.browse(user, "POST", answers, map[string]any{"project_id": last, "expected_revision": 1, "reply": "Yes"}), 200, "")
	f.wantInbox("answered", user, 0, 1, 0)
}

func TestInboxShowsAgentsThatDidNotAnswer(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	shared, hers := f.job(f.builder, "active"), f.job(f.builder, "active")
	f.edit(hers, f.builder, 200, "", map[string]any{"asked_by": "Kim"})
	for job, kind := range map[string]string{shared: "unreachable", hers: "no_answer"} {
		if _, err := f.store.DB().Exec(`INSERT INTO job_log(project_id,job_id,job_revision,kind,actor_id,worker_id,body,detail,created_at) VALUES(?,?,1,?,'x',?,'','','2027-01-01T00:00:00Z')`, f.project, job, kind, f.builder); err != nil {
			t.Fatal(err)
		}
	}
	want := func(step string, who browser, reasons ...string) {
		t.Helper()
		got := f.inbox(who)
		have := []string{}
		for _, item := range got.AgentProblems {
			have = append(have, item.Reason)
		}
		slices.Sort(have)
		if !slices.Equal(have, reasons) || got.Count != 0 {
			t.Fatalf("%s: %v (counted %d), want %v", step, have, got.Count, reasons)
		}
	}
	want("both jobs moved just now", sam)
	if _, err := f.store.DB().Exec(`UPDATE job_wait_clocks SET quiet_since_unix=5; UPDATE jobs SET created_at='2026-12-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	want("nobody recorded", sam, "unreachable")
	want("her own as well", kim, "no_answer", "unreachable")
	f.edit(shared, f.builder, 200, "", map[string]any{"progress": map[string]any{"summary": "Back at it"}})
	want("it moved", sam)
}

// What jobs v22 had where v23 differs.
const (
	oldProjectUsersTableSQL = `CREATE TABLE project_users (project_id TEXT PRIMARY KEY REFERENCES projects(id),user_id TEXT NOT NULL REFERENCES users(id),set_at TEXT NOT NULL,actor_id TEXT NOT NULL)`
	oldJobQuestionsTableSQL = `CREATE TABLE job_questions (project_id TEXT NOT NULL,id TEXT NOT NULL,job_id TEXT NOT NULL,worker_id TEXT NOT NULL,actor_id TEXT NOT NULL,user_id TEXT NOT NULL REFERENCES users(id),
	 question TEXT NOT NULL,detail TEXT NOT NULL,options_json TEXT NOT NULL,recommended TEXT NOT NULL,held_step TEXT NOT NULL,blocker_id TEXT NOT NULL,state TEXT NOT NULL,
	 withdraw_reason TEXT NOT NULL DEFAULT '',revision INTEGER NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,PRIMARY KEY(project_id,id))`
)

// The version before had one person per project, and several logins could say
// they were that person without a check.
func TestPeopleUpgradeKeepsQuestionsAndSplitsLogins(t *testing.T) {
	f := newQuestionFixture(t)
	f.person(samLogin, "Sam")
	f.person(kimLogin, "Kim")
	job := f.job(f.builder, "active")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	rows, err := f.store.DB().Query(`SELECT sql FROM sqlite_schema WHERE tbl_name IN ('job_question_replies','question_pushes') AND sql IS NOT NULL ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	old := []string{oldProjectUsersTableSQL, oldJobQuestionsTableSQL}
	for rows.Next() {
		var statement string
		if err := rows.Scan(&statement); err != nil {
			t.Fatal(err)
		}
		old = append(old, statement)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"job_visitors", "reply_pushes", "job_files", "question_pushes", "job_question_replies", "job_questions", "job_requesters"} {
		exec(`DROP TABLE ` + table)
	}
	for _, statement := range old {
		exec(statement)
	}
	var sam, samPrincipal, kimPrincipal string
	if err := f.store.DB().QueryRow(`SELECT (SELECT id FROM users WHERE name='Sam'),(SELECT principal_id FROM user_logins l JOIN users u ON u.id=l.user_id WHERE u.name='Sam'),(SELECT principal_id FROM user_logins l JOIN users u ON u.id=l.user_id WHERE u.name='Kim')`).Scan(&sam, &samPrincipal, &kimPrincipal); err != nil {
		t.Fatal(err)
	}
	// Kim's login had said "I'm Sam".
	exec(`UPDATE user_logins SET linked_at='2026-12-21T00:00:00Z' WHERE principal_id=?`, samPrincipal)
	exec(`UPDATE user_logins SET user_id=?,linked_at='2026-12-22T00:00:00Z' WHERE principal_id=?`, sam, kimPrincipal)
	exec(`DELETE FROM users WHERE name='Kim'`)
	// Names the version before allowed.
	for id, name := range map[string]string{"user_a": "sam 2", "user_b": "SAM", "user_c": "Everyone"} {
		exec(`INSERT INTO users(id,name,created_at,actor_id) VALUES(?,?,'2026-12-22T00:00:00Z','x')`, id, name)
	}
	exec(`INSERT INTO project_users VALUES(?,?,'2026-12-22T00:00:00Z','x')`, f.project, sam)
	exec(`INSERT INTO user_devices(id,user_id,principal_id,endpoint,public_key,auth_secret,origin,silent,created_at) VALUES('device_kim',?,?,'https://web.push.apple.com/kim','k','s','http://localhost',0,'2026-12-22T00:00:00Z')`, sam, kimPrincipal)
	for id, state := range map[string]string{"question_open": "open", "question_replied": "replied", "question_done": "answered"} {
		exec(`INSERT INTO job_questions VALUES(?,?,?,?,'x',?,'Which?','','[]','','Paint','',?,'',2,'2026-12-22T00:00:00Z','2026-12-22T00:00:00Z')`, f.project, id, job, f.builder, sam, state)
	}
	for id, principal := range map[string]string{"question_replied": kimPrincipal, "question_done": samPrincipal} {
		exec(`INSERT INTO job_question_replies(project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at) VALUES(?,?,'user',?,'',?,'Red','sent','2026-12-22T01:00:00Z')`, f.project, id, sam, principal)
	}
	exec(`INSERT INTO question_pushes(project_id,question_id,device_id,due_at,created_at) VALUES(?,'question_open','device_kim',1,1)`, f.project)
	exec(`DROP INDEX job_change_entries_recent`)
	exec(dropFinishClosing)
	exec(dropChangeSize)
	exec(`UPDATE metadata SET value='22' WHERE key='schema:jobs'`)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), f.store.DB()); err != nil || !match {
		t.Fatalf("migrated schema differs from baseline: %v", err)
	}
	first, second := f.login(samLogin, f.project), f.login(kimLogin, f.project)
	a, b := f.inbox(first), f.inbox(second)
	if a.User.ID != sam || a.User.Name != "Sam" || b.User.Name != "Sam 4" {
		t.Fatalf("people after the upgrade: %+v and %+v", a.User, b.User)
	}
	var names string
	if err := f.store.DB().QueryRow(`SELECT group_concat(name) FROM (SELECT name FROM users WHERE id IN ('user_a','user_b','user_c') ORDER BY id)`).Scan(&names); err != nil || names != "sam 2,SAM 3,Everyone 2" {
		t.Fatalf("names after the upgrade: %s, %v", names, err)
	}
	f.wantInbox("Sam", first, 1, 0, 1)
	f.wantInbox("the split login", second, 1, 1, 0)
	if name := b.WaitingForAgent[0].Replies[0].Name; name != "Sam 4" {
		t.Fatalf("the reply is by %q", name)
	}
	var devices, pushes int
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM user_devices WHERE user_id=?),(SELECT count(*) FROM question_pushes)`, b.User.ID).Scan(&devices, &pushes); err != nil || devices != 1 || pushes != 1 {
		t.Fatalf("devices %d, waiting notifications %d: %v", devices, pushes, err)
	}
}

// browseAs is a browser write that several goroutines can make at once.
func (f *questionFixture) browseAs(b browser, key, path string, body any) int {
	encoded, _ := json.Marshal(body)
	return f.serve(browserPost(f.store.InstanceID(), b, key, path, encoded)).Code
}
