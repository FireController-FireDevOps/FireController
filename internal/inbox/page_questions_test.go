package inbox_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

type pageQuestionsView struct {
	Items []struct {
		ConversationID string `json:"conversation_id"`
		Questions      []struct {
			ID, Question, State string
			CloseReason         string `json:"close_reason"`
			Replies             []struct {
				WorkerName string `json:"worker_name"`
				Body       string
			}
		}
	}
	Truncated bool
}

func TestPageQuestionReachesCoordinatorAndAnswerReturnsToPage(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) VALUES(?,'job_fixture','Fixture','','`+f.sender+`','active',1,'2026-12-22T00:00:00Z','2026-12-22T00:00:00Z')`, f.a); err != nil {
		t.Fatal(err)
	}
	path := f.path(f.a, "page-questions")
	body := func(question, conversation string) map[string]string {
		return map[string]string{"page": "job", "page_id": "job_fixture", "question": question, "conversation_id": conversation}
	}
	ask := func(token, key string, body map[string]string) *httptest.ResponseRecorder {
		return f.request("POST", path, token, "", key, body)
	}
	view := func() pageQuestionsView {
		t.Helper()
		var v pageQuestionsView
		decode(t, f.request("GET", path+"?page=job&page_id=job_fixture", f.readonly, "", "", nil), http.StatusOK, &v)
		return v
	}

	errorCode(t, ask(f.clientA, "no-coordinator", body("Why?", "")), http.StatusConflict, "no_role_holder")
	decode(t, f.request("PUT", f.path(f.a, "roles/coordinator"), f.clientA, "", "coordinator", map[string]any{"expected_revision": 0, "worker_id": f.recipient}), http.StatusOK, nil)
	errorCode(t, ask(f.readonly, "read-only", body("Why?", "")), http.StatusForbidden, "forbidden")
	errorCode(t, ask(f.clientA, "blank", body("  ", "")), http.StatusBadRequest, "validation_failed")
	errorCode(t, ask(f.clientA, "no-page", map[string]string{"page": "pull", "page_id": "7", "question": "Why?"}), http.StatusNotFound, "not_found")
	errorCode(t, ask(f.clientA, "bad-page", map[string]string{"page": "pull", "page_id": "07", "question": "Why?"}), http.StatusBadRequest, "validation_failed")

	var first, replay receipt
	decode(t, ask(f.clientA, "ask", body("Why is this waiting?", "")), http.StatusCreated, &first)
	decode(t, ask(f.clientA, "ask", body("Why is this waiting?", "")), http.StatusCreated, &replay)
	if replay != first {
		t.Fatalf("a retried question was sent twice: %+v %+v", first, replay)
	}
	pending := f.inbox(f.a, f.clientA, f.recipient, "?unacknowledged=true").Items
	if len(pending) != 1 || pending[0].Kind != "question" || !strings.HasPrefix(pending[0].Preview, "Question from the job job_fixture page: Why is this waiting?") {
		t.Fatalf("the coordinator did not get one question: %+v", pending)
	}
	mailbox := pending[0].SenderWorkerID
	if v := view(); len(v.Items) != 1 || v.Items[0].Questions[0].Question != "Why is this waiting?" || v.Items[0].Questions[0].State != "open" {
		t.Fatalf("the page does not show the open question: %+v", v)
	}

	// The page is not a worker anyone can message, assign or see in the roster.
	errorCode(t, f.request("POST", f.path(f.a, "messages"), f.clientA, f.recipient, "direct", map[string]string{"recipient_worker_id": mailbox, "body": "Hello"}), http.StatusConflict, "worker_retired")
	other := f.send(f.a, f.clientA, f.sender, f.recipient, "Unrelated", "", "")
	errorCode(t, f.request("POST", f.path(f.a, "messages"), f.clientA, f.recipient, "elsewhere", map[string]string{"recipient_worker_id": mailbox, "body": "Hello", "reply_to_message_id": other.ID}), http.StatusConflict, "worker_retired")
	var roster struct{ Items []struct{ ID string } }
	decode(t, f.request("GET", f.path(f.a, "workers"), f.clientA, "", "", nil), http.StatusOK, &roster)
	for _, worker := range roster.Items {
		if worker.ID == mailbox {
			t.Fatal("the page mailbox is in the worker roster")
		}
	}

	// A message to another worker in the thread is not an answer to the page.
	f.send(f.a, f.clientA, f.recipient, f.sender, "Do you know?", first.ID, "")
	f.send(f.a, f.clientA, f.recipient, mailbox, "It waits for CI.", first.ID, "")
	v := view()
	if q := v.Items[0].Questions[0]; q.State != "answered" || len(q.Replies) != 1 || q.Replies[0].Body != "It waits for CI." || q.Replies[0].WorkerName != "Overseer" {
		t.Fatalf("the reply is not on the page: %+v", v)
	}

	var followUp receipt
	decode(t, ask(f.clientA, "follow-up", body("For how long?", first.ConversationID)), http.StatusCreated, &followUp)
	if followUp.ConversationID != first.ConversationID {
		t.Fatalf("the follow-up left its conversation: %+v", followUp)
	}
	errorCode(t, ask(f.clientA, "wrong-thread", body("Why?", other.ConversationID)), http.StatusNotFound, "not_found")
	decode(t, f.request("POST", f.path(f.a, "messages/"+followUp.ID+"/ack"), f.clientA, f.recipient, "close", map[string]string{"close_reason": "CI has passed."}), http.StatusOK, nil)
	v = view()
	if q := v.Items[0].Questions; len(v.Items) != 1 || len(q) != 2 || q[1].State != "closed" || q[1].CloseReason != "CI has passed." || len(q[0].Replies) != 1 || len(q[1].Replies) != 0 {
		t.Fatalf("the closed follow-up is wrong: %+v", v)
	}
	var changes int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events WHERE event_type='page_question.changed' AND resource_id=?`, first.ConversationID).Scan(&changes); err != nil || changes != 4 {
		t.Fatalf("got %d page updates, want one per question, reply and close: %v", changes, err)
	}
	if err := inbox.ValidateSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatalf("a backup would refuse page questions: %v", err)
	}
}

// A person asking from a page hears when the coordinator won't see it soon.
func TestPageQuestionTellsAskerAboutUnreachableCoordinator(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) VALUES(?,'job_fixture','Fixture','','`+f.sender+`','active',1,'2026-12-22T00:00:00Z','2026-12-22T00:00:00Z')`, f.a); err != nil {
		t.Fatal(err)
	}
	decode(t, f.request("PUT", f.path(f.a, "roles/coordinator"), f.clientA, "", "coordinator", map[string]any{"expected_revision": 0, "worker_id": f.recipient}), http.StatusOK, nil)
	ask := func(key, want string) {
		t.Helper()
		var got struct {
			Outcome string
			Notice  struct {
				WorkerID string `json:"worker_id"`
				State    string
				Message  string
			} `json:"worker_notice"`
		}
		decode(t, f.request("POST", f.path(f.a, "page-questions"), f.clientA, "", key, map[string]string{"page": "job", "page_id": "job_fixture", "question": "Why?"}), http.StatusCreated, &got)
		if got.Outcome != "sent" || got.Notice.State != want || want != "" && (got.Notice.WorkerID != f.recipient || !strings.Contains(got.Notice.Message, "coordinator")) {
			t.Fatalf("%s: got %+v, want state %q", key, got, want)
		}
	}
	f.askNotice = true
	ask("unreachable", "no_wake_location")
	if _, err := f.store.DB().Exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'away')`, f.a, f.recipient); err != nil {
		t.Fatal(err)
	}
	ask("paused", "paused")
	f.askNotice = false
	ask("paused", "")
}
