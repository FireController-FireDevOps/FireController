package inbox_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

type workerInboxesView struct {
	PeopleID string `json:"people_id"`
	Items    []struct {
		WorkerID     string `json:"worker_id"`
		Name         string
		Roles        []string
		Questions    int
		Messages     int
		Notices      int
		WaitingSince string `json:"waiting_since"`
		ActiveJobs   int    `json:"active_jobs"`
	}
}

// A person writes to one agent from its own page, and the counts beside every
// agent follow: open questions first, then other messages, and FireController's
// own notices never move anybody up.
func TestWorkerPageMessagesAndInboxOrder(t *testing.T) {
	f := setup(t)
	path := f.path(f.a, "page-questions")
	ask := func(worker, key, question string) receipt {
		t.Helper()
		var sent receipt
		decode(t, f.request("POST", path, f.clientA, "", key, map[string]string{"page": "worker", "page_id": worker, "question": question}), http.StatusCreated, &sent)
		return sent
	}
	list := func() (out workerInboxesView) {
		t.Helper()
		decode(t, f.request("GET", f.path(f.a, "worker-inboxes"), f.readonly, "", "", nil), http.StatusOK, &out)
		return out
	}
	order := func(view workerInboxesView) (ids []string) {
		for _, item := range view.Items {
			ids = append(ids, item.WorkerID)
		}
		return ids
	}

	report := f.send(f.a, f.clientA, f.sender, f.recipient, "All done", "", "")
	first := ask(f.sender, "ask", "Are you still on this?")
	view := list()
	if got := order(view); len(got) < 2 || got[0] != f.sender || got[1] != f.recipient || view.Items[0].Questions != 1 || view.Items[1].Messages != 1 || view.Items[0].WaitingSince == "" {
		t.Fatalf("wrong order or counts: %+v", view)
	}
	if slices.Contains(order(view), view.PeopleID) {
		t.Fatal("the page mailbox is listed as a worker")
	}

	pending := f.inbox(f.a, f.clientA, f.sender, "?unacknowledged=true&from=workers&kind=question").Items
	if len(pending) != 1 || pending[0].ID != first.ID || !strings.HasPrefix(pending[0].Preview, "Message: Are you still on this?") || pending[0].SenderWorkerID != view.PeopleID {
		t.Fatalf("the agent did not get the message: %+v", pending)
	}
	if got := f.inbox(f.a, f.clientA, f.sender, "?from=controller").Items; len(got) != 0 {
		t.Fatalf("a person's message counts as a notice: %+v", got)
	}
	f.send(f.a, f.clientA, f.sender, view.PeopleID, "Yes, nearly done.", first.ID, "")
	var page pageQuestionsView
	decode(t, f.request("GET", path+"?page=worker&page_id="+f.sender, f.readonly, "", "", nil), http.StatusOK, &page)
	if q := page.Items[0].Questions[0]; q.State != "answered" || q.Replies[0].Body != "Yes, nearly done." {
		t.Fatalf("the reply is not on the worker's page: %+v", page)
	}

	// Seeing a report is dealing with it, so it moves to the handled part.
	f.transition(f.a, f.clientA, f.recipient, report.ID, "seen", "")
	if view := list(); view.Items[0].Questions+view.Items[0].Messages != 0 {
		t.Fatalf("something still waits: %+v", view)
	}
	if got := f.inbox(f.a, f.clientA, f.recipient, "?handled=true&newest=true").Items; len(got) != 1 || got[0].ID != report.ID {
		t.Fatalf("the handled report is missing: %+v", got)
	}
	errorCode(t, f.request("GET", f.path(f.a, "inbox/"+f.recipient)+"?from=anyone", f.clientA, "", "", nil), http.StatusBadRequest, "validation_failed")

	for _, gone := range []string{"worker_missing", view.PeopleID} {
		errorCode(t, f.request("POST", path, f.clientA, "", "gone-"+gone, map[string]string{"page": "worker", "page_id": gone, "question": "Hello?"}), http.StatusNotFound, "not_found")
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'coordinator',?,1,'someone','2026-12-23T00:00:00Z')`, f.a, f.sender); err != nil {
		t.Fatal(err)
	}
	checkRoles := func(want []string) {
		t.Helper()
		for _, item := range list().Items {
			if item.WorkerID == f.sender {
				if !slices.Equal(item.Roles, want) {
					t.Fatalf("held roles %v, want %v", item.Roles, want)
				}
				return
			}
		}
		t.Fatal("missing worker")
	}
	checkRoles([]string{"coordinator"})
	if _, err := f.store.DB().Exec(`INSERT INTO worker_retirements(project_id,worker_id,retired_at,actor_id) VALUES(?,?,'2026-12-24T00:00:00Z','someone')`, f.a, f.sender); err != nil {
		t.Fatal(err)
	}
	checkRoles(nil)
	errorCode(t, f.request("POST", path, f.clientA, "", "retired", map[string]string{"page": "worker", "page_id": f.sender, "question": "Hello?"}), http.StatusConflict, "worker_retired")
}
