package jobs_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

type pageMessageView struct {
	ID, Question, State string
	Waiting             bool
	Replies             []struct {
		ID, Body   string
		WorkerName string `json:"worker_name"`
		Unread     bool
		Late       bool
	}
}

type pageView struct {
	To struct {
		Kind       string
		WorkerName string `json:"worker_name"`
	}
	Items []struct {
		ConversationID string `json:"conversation_id"`
		UserName       string `json:"user_name"`
		Mine           bool
		Questions      []pageMessageView
	}
}

type sentMessage struct {
	ID             string
	ConversationID string `json:"conversation_id"`
}

type personReplies struct {
	Count   int `json:"needs_answer_count"`
	Replies []struct {
		ProjectID string `json:"project_id"`
		Page      string
		PageID    string `json:"page_id"`
		JobTitle  string `json:"job_title"`
		To        struct {
			Kind       string
			WorkerName string `json:"worker_name"`
		}
		ConversationID string `json:"conversation_id"`
		Questions      []pageMessageView
	}
}

type messageFixture struct{ *questionFixture }

func newMessageFixture(t *testing.T) messageFixture {
	f := messageFixture{newQuestionFixture(t)}
	inbox.Register(f.mux, f.store)
	return f
}

func (f messageFixture) pages() string { return "/api/v1/projects/" + f.project + "/page-questions" }

func (f messageFixture) write(b browser, job, text, conversation string) sentMessage {
	f.t.Helper()
	body := map[string]any{"page": "job", "page_id": job, "question": text}
	if conversation != "" {
		body["conversation_id"] = conversation
	}
	var out sentMessage
	decodeResponse(f.t, f.want(f.browse(b, "POST", f.pages(), body), 201, ""), &out)
	return out
}

func (f messageFixture) page(b browser, job string) pageView {
	f.t.Helper()
	var out pageView
	decodeResponse(f.t, f.want(f.browse(b, "GET", f.pages()+"?page=job&page_id="+job, nil), 200, ""), &out)
	return out
}

func (f messageFixture) replies(b browser) personReplies {
	f.t.Helper()
	var out personReplies
	decodeResponse(f.t, f.want(f.browse(b, "GET", "/api/v1/projects/"+f.project+"/my-questions", nil), 200, ""), &out)
	return out
}

func (f messageFixture) reply(worker, to, text string) string {
	f.t.Helper()
	var mailbox string
	if err := f.store.DB().QueryRow(`SELECT id FROM workers WHERE project_id=? AND name='Page questions'`, f.project).Scan(&mailbox); err != nil {
		f.t.Fatal(err)
	}
	var out sentMessage
	decodeResponse(f.t, f.want(f.agent("POST", "/messages", worker, map[string]any{"recipient_worker_id": mailbox, "body": text, "reply_to_message_id": to}), 201, ""), &out)
	return out.ID
}

// open is how many unanswered page messages a worker holds.
func (f messageFixture) open(worker string) int {
	f.t.Helper()
	var n int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages m JOIN inbox_recipient_state r ON r.message_id=m.id AND r.worker_id=m.recipient_worker_id
		WHERE m.recipient_worker_id=? AND m.question_state='open' AND r.acknowledged=0`, worker).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestMessageToAJobsAgentBringsTheReplyToItsSender(t *testing.T) {
	f := newMessageFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	job := f.job(f.builder, "active")
	if to := f.page(sam, job).To; to.Kind != "holder" || to.WorkerName != "builder" {
		t.Fatalf("goes to %+v", to)
	}
	first := f.write(sam, job, "Can people choose the amount?", "")
	f.wantMessage(f.builder, "Message from Sam on job "+job+": Can people choose the amount?")
	second := f.write(sam, job, "And the colour?", "")

	// Each reply belongs to the message it answers, whatever the order.
	f.reply(f.builder, second.ID, "Any colour.")
	if got := f.open(f.builder); got != 1 {
		t.Fatalf("answering one message left %d open", got)
	}
	answer := f.reply(f.builder, first.ID, "Yes, from $10.")
	got := f.replies(sam)
	if got.Count != 0 || len(got.Replies) != 2 || got.Replies[0].ConversationID != first.ConversationID || got.Replies[0].PageID != job || got.Replies[0].JobTitle != "Job" || got.Replies[0].To.Kind != "holder" || got.Replies[0].To.WorkerName != "builder" {
		t.Fatalf("Sam's replies: %+v", got)
	}
	if q := got.Replies[0].Questions; len(q) != 1 || q[0].State != "answered" || len(q[0].Replies) != 1 || q[0].Replies[0].Body != "Yes, from $10." || !q[0].Replies[0].Unread {
		t.Fatalf("the reply is not with its message: %+v", q)
	}
	if other := f.replies(kim); len(other.Replies) != 0 {
		t.Fatalf("Kim got Sam's replies: %+v", other)
	}
	for _, item := range f.page(kim, job).Items {
		if item.Mine || item.UserName != "Sam" || item.Questions[0].Replies[0].Unread {
			t.Fatalf("Kim sees %+v", item)
		}
	}
	f.want(f.browse(kim, "POST", f.pages(), map[string]any{"page": "job", "page_id": job, "question": "Me too?", "conversation_id": first.ConversationID}), 403, "not_your_conversation")

	// Only the reply that was shown is read: another one stays new.
	later := f.reply(f.builder, first.ID, "Up to $500.")
	read := f.pages() + "/read"
	seen := map[string]any{"project_id": f.project, "conversation_id": first.ConversationID, "reply_ids": []string{answer}}
	f.want(f.browse(kim, "POST", read, seen), 404, "not_found")
	f.want(f.browse(sam, "POST", read, seen), 200, "")
	if got = f.replies(sam); len(got.Replies) != 2 || len(got.Replies[0].Questions[0].Replies) != 2 || got.Replies[0].Questions[0].Replies[0].Unread || !got.Replies[0].Questions[0].Replies[1].Unread {
		t.Fatalf("after reading the first reply: %+v", got)
	}

	// Clean-up keeps what Sam has not read, until Sam leaves the project.
	prune := func() int64 {
		t.Helper()
		n, err := inbox.PruneAcknowledgedConversations(t.Context(), f.store, time.Now().Add(time.Hour), true)
		if err != nil {
			t.Fatal(err)
		}
		return n["inbox_conversations"]
	}
	if n := prune(); n != 0 {
		t.Fatalf("clean-up would remove %d unread conversations", n)
	}
	f.want(f.browse(sam, "POST", f.pages(), map[string]any{"page": "job", "page_id": job, "question": "Thanks. And refunds?", "conversation_id": first.ConversationID, "read_reply_ids": []string{later}}), 201, "")
	if got = f.replies(sam); len(got.Replies) != 1 || got.Replies[0].ConversationID != second.ConversationID {
		t.Fatalf("writing back did not read the replies: %+v", got)
	}
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_write=0 WHERE credential_id=(SELECT c.id FROM credentials c JOIN user_logins l ON l.principal_id=c.principal_id JOIN users u ON u.id=l.user_id WHERE u.name='Sam')`); err != nil {
		t.Fatal(err)
	}
	if n := prune(); n != 1 {
		t.Fatalf("clean-up would remove %d conversations of someone who left, want the answered one", n)
	}
	if err := inbox.ValidateSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatalf("a backup would refuse these messages: %v", err)
	}
}

func TestUnansweredMessageFollowsTheJob(t *testing.T) {
	f := newMessageFixture(t)
	sam := f.person(samLogin, "Sam")
	job := f.job(f.builder, "active")
	sent := f.write(sam, job, "Leave the seeds out.", "")
	f.reply(f.builder, f.write(sam, job, "Answered already?", "").ID, "Yes.")

	f.edit(job, f.asker, 200, "", map[string]any{"worker_id": f.asker})
	if f.open(f.builder) != 0 || f.open(f.asker) != 1 {
		t.Fatalf("after the handover: %d with the old agent, %d with the new", f.open(f.builder), f.open(f.asker))
	}
	f.edit(job, f.asker, 200, "", map[string]any{"progress": map[string]any{"summary": "Started"}})
	var moves int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events WHERE event_type='message.sent' AND revision>1 AND resource_id=?`, sent.ID).Scan(&moves); err != nil || moves != 1 {
		t.Fatalf("the message moved %d times: %v", moves, err)
	}

	// Nobody has the job: the message waits, and so does a new one.
	f.edit(job, f.asker, 200, "", map[string]any{"worker_id": "", "status": "parked"})
	fresh := f.write(sam, job, "Anyone there?", "")
	page := f.page(sam, job)
	if page.To.Kind != "next_holder" || f.open(f.asker) != 0 {
		t.Fatalf("unassigned: goes to %+v, %d still with the old agent", page.To, f.open(f.asker))
	}
	waiting := 0
	for _, item := range page.Items {
		for _, q := range item.Questions {
			if len(q.Replies) > 0 && strings.Contains(q.Replies[0].Body, "Anyone") {
				t.Fatalf("a waiting message shows as a reply: %+v", q)
			}
			if q.Waiting {
				waiting++
			}
		}
	}
	if waiting != 2 {
		t.Fatalf("%d messages say they wait, want 2", waiting)
	}
	f.edit(job, f.asker, 200, "", map[string]any{"worker_id": f.builder, "status": "active"})
	if got := f.open(f.builder); got != 2 {
		t.Fatalf("the next agent got %d of 2 waiting messages", got)
	}
	f.reply(f.builder, fresh.ID, "Here now.")
	f.reply(f.builder, sent.ID, "Will do.")
	if f.open(f.builder) != 0 {
		t.Fatal("answered messages are still open")
	}

	// An agent that no longer has the job can still answer, marked as late, and the
	// new one still has to.
	handed := f.write(sam, job, "Which seeds?", "")
	f.edit(job, f.asker, 200, "", map[string]any{"worker_id": f.asker})
	f.reply(f.builder, handed.ID, "Sesame.")
	if f.open(f.asker) != 1 {
		t.Fatal("a late reply settled the new agent's message")
	}
	f.reply(f.asker, handed.ID, "Poppy.")
	for _, item := range f.replies(sam).Replies {
		for _, q := range item.Questions {
			if q.ID == handed.ID && (len(q.Replies) != 2 || !q.Replies[0].Late || q.Replies[1].Late) || q.ID == fresh.ID && q.Replies[0].Late {
				t.Fatalf("late marks: %+v", q)
			}
		}
	}

	// A waiting message is not left behind: with nobody to get it, the job can't
	// finish.
	f.edit(job, f.asker, 200, "", map[string]any{"worker_id": "", "status": "parked"})
	left := f.write(sam, job, "Still here?", "")
	f.edit(job, f.asker, 409, "messages_waiting", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	f.want(f.agent("PUT", "/roles/coordinator", "", map[string]any{"expected_revision": 0, "worker_id": f.asker}), 200, "")
	f.edit(job, f.asker, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	if f.open(f.asker) != 1 {
		t.Fatal("the coordinator did not get the waiting message")
	}
	f.reply(f.asker, left.ID, "Yes.")
	f.want(f.agent("PUT", "/roles/coordinator", "", map[string]any{"expected_revision": 1, "worker_id": ""}), 200, "")

	// A job can lose its agent as it finishes. Its waiting message then goes to the
	// coordinator, or stays with that agent when there is none.
	for revision, coordinator := range []string{"", f.asker} {
		ending := f.job(f.builder, "active")
		asked := f.write(sam, ending, "Before you go?", "")
		if coordinator != "" {
			f.want(f.agent("PUT", "/roles/coordinator", "", map[string]any{"expected_revision": 1 + revision, "worker_id": coordinator}), 200, "")
		}
		f.edit(ending, f.builder, 200, "", map[string]any{"worker_id": "", "status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
		holder := f.builder
		if coordinator != "" {
			holder = coordinator
		}
		if f.open(holder) != 1 || f.open(f.builder)+f.open(f.asker) != 1 {
			t.Fatalf("coordinator %q: %d with the last agent, %d with the coordinator", coordinator, f.open(f.builder), f.open(f.asker))
		}
		f.reply(holder, asked.ID, "Done.")
	}
	f.want(f.agent("PUT", "/roles/coordinator", "", map[string]any{"expected_revision": 3, "worker_id": ""}), 200, "")

	// A finished job keeps its agent. Without one, nobody would ever take it.
	done := f.job("", "active")
	f.edit(done, f.asker, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Done"}, "what_changed": map[string]any{"size": "none"}})
	f.want(f.browse(sam, "POST", f.pages(), map[string]any{"page": "job", "page_id": done, "question": "Why?"}), 409, "no_role_holder")
	if to := f.page(sam, done).To; to.Kind != "nobody" {
		t.Fatalf("a finished job without an agent goes to %+v", to)
	}
	f.want(f.agent("PUT", "/roles/coordinator", "", map[string]any{"expected_revision": 4, "worker_id": f.asker}), 200, "")
	f.write(sam, done, "Why?", "")
	if f.open(f.asker) != 1 {
		t.Fatal("the coordinator did not get a message about a finished job")
	}
	if err := inbox.ValidateSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatalf("a backup would refuse moved messages: %v", err)
	}
}

// Neither the page nor the inbox may drop a reply nobody has read, and reading
// clears only what was shown.
func TestUnreadReplyToAnOldMessageStaysVisible(t *testing.T) {
	f := newMessageFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	job := f.job(f.builder, "active")
	first := f.write(sam, job, "Can people choose the amount?", "")
	late := f.reply(f.builder, first.ID, "Yes.")
	shown := []string{}
	for n := range 21 {
		next := f.write(sam, job, fmt.Sprintf("And %d?", n), first.ConversationID)
		shown = append(shown, f.reply(f.builder, next.ID, "Yes."))
	}
	unread := func(questions []pageMessageView) (ids []string) {
		for _, q := range questions {
			for _, reply := range q.Replies {
				if reply.Unread {
					ids = append(ids, reply.ID)
				}
			}
		}
		return ids
	}
	all := append([]string{late}, shown...)
	inInbox := func() []string { return unread(f.replies(sam).Replies[0].Questions) }
	if got := unread(f.page(sam, job).Items[0].Questions); !slices.Equal(got, all) {
		t.Fatalf("the page shows %d of %d new replies", len(got), len(all))
	}
	if got := inInbox(); !slices.Equal(got, all) {
		t.Fatalf("the inbox shows %d of %d new replies", len(got), len(all))
	}
	if questions := f.page(kim, job).Items[0].Questions; len(questions) != 20 || questions[0].ID == first.ID {
		t.Fatalf("someone else sees %d messages", len(questions))
	}
	read := map[string]any{"project_id": f.project, "conversation_id": first.ConversationID, "reply_ids": shown}
	f.want(f.browse(sam, "POST", f.pages()+"/read", read), 200, "")
	if got := inInbox(); !slices.Equal(got, []string{late}) {
		t.Fatalf("reading the newer ones left %v, want the one that was not shown", got)
	}
	read["reply_ids"] = []string{}
	f.want(f.browse(sam, "POST", f.pages()+"/read", read), 400, "validation_failed")
}

func TestReplyToAnotherProjectFromTheInbox(t *testing.T) {
	f := newMessageFixture(t)
	here := f.project
	other := f.createProject("other", "example/other")
	user := f.login(f.admin, here)
	f.project, f.token = other, f.grant(other, "synthetic-message-other-agent-1", "read", "write")
	f.asker, f.builder = f.createWorker(other, "asker"), f.createWorker(other, "builder")
	job := f.job(f.builder, "active")
	f.project = here
	body := map[string]any{"project_id": other, "page": "job", "page_id": job, "question": "Go on?"}
	var sent sentMessage
	decodeResponse(t, f.want(f.browse(user, "POST", f.pages(), body), 201, ""), &sent)
	f.project = other
	answer := f.reply(f.builder, sent.ID, "Yes.")
	f.project = here
	got := f.replies(user)
	if len(got.Replies) != 1 || got.Replies[0].ProjectID != other {
		t.Fatalf("replies: %+v", got)
	}
	f.want(f.browse(user, "POST", f.pages()+"/read", map[string]any{"project_id": other, "conversation_id": sent.ConversationID, "reply_ids": []string{answer}}), 200, "")
	if got = f.replies(user); len(got.Replies) != 0 {
		t.Fatalf("still unread: %+v", got)
	}
}
