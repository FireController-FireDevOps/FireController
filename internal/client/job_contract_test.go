package client

import (
	"strings"
	"testing"
)

func TestJobFinishAndWorkReadCompatibility(t *testing.T) {
	if !validJobFinish(nil) || !validJobWork(nil) {
		t.Fatal("missing optional fields rejected")
	}
	f := &JobFinish{DoneWhen: "Published", Versions: []JobDoneWhenVersion{}, ClosedAs: "done"}
	if !validJobFinish(f) {
		t.Fatal("valid finish rejected")
	}
	f.Check = &JobCheck{Note: "ok", WorkerID: "one", CreatedAt: "2026-12-01T00:00:00Z"}
	if validJobFinish(f) {
		t.Fatal("check without result accepted")
	}
	w := &JobWork{State: "nobody", Reason: "unassigned", LastMovedAt: "2026-12-01T00:00:00Z"}
	if !validJobWork(w) {
		t.Fatal("valid work rejected")
	}
	w.State = "working"
	if validJobWork(w) {
		t.Fatal("unassigned and working accepted")
	}
	if ValidateAddJobFile(AddJobFileRequest{Caption: "text", Data: strings.Repeat("a", 3<<20)}) == nil {
		t.Fatal("oversize file accepted")
	}
}

func TestJobQuestionRetainsOpaqueAuthor(t *testing.T) {
	const now = "2026-12-01T00:00:00Z"
	q := JobQuestion{ID: "q", JobID: "j", State: "open", Revision: 1, Question: "Ready?", HeldStep: "Publish",
		Options: []string{}, Replies: []JobQuestionReply{}, CreatedAt: now, UpdatedAt: now}
	for _, worker := range []string{"worker:retained", "retained/worker 雪", "", strings.Repeat("a", 4097)} {
		q.WorkerID = worker
		if validJobQuestions("j", []JobQuestion{q}) != (worker != "" && len(worker) < 4096) {
			t.Fatalf("unexpected validation for %d-byte author", len(worker))
		}
	}
}
