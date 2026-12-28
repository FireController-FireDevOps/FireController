package client

import (
	"encoding/json"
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

func TestJobFinishRetainsOpaqueBoundedAuthors(t *testing.T) {
	const now = "2026-12-01T00:00:00Z"
	const retained = "retained/worker 雪"
	if validID(retained) {
		t.Fatal("opaque attribution must remain invalid as a route selector")
	}
	fixture := func() *JobFinish {
		return &JobFinish{
			DoneWhen: "Published",
			Result:   &JobResult{Delivered: "Published", WorkerID: retained, CreatedAt: now},
			Check:    &JobCheck{Note: "Compared", WorkerID: retained, CreatedAt: now},
			Versions: []JobDoneWhenVersion{{Text: "Published", WorkerID: retained, CreatedAt: now}},
		}
	}
	if !validJobFinish(fixture()) {
		t.Fatal("valid retained opaque finish attribution rejected")
	}
	for _, field := range []struct {
		name         string
		set          func(*JobFinish, string)
		emptyAllowed bool
	}{
		{"result", func(f *JobFinish, id string) { f.Result.WorkerID = id }, true},
		{"check", func(f *JobFinish, id string) { f.Check.WorkerID = id }, false},
		{"version", func(f *JobFinish, id string) { f.Versions[0].WorkerID = id }, true},
	} {
		t.Run(field.name, func(t *testing.T) {
			for _, tc := range []struct {
				id string
				ok bool
			}{
				{retained, true},
				{"retained/worker\t雪", true},
				{strings.Repeat("x", 127) + "/", true},
				{"", field.emptyAllowed},
				{strings.Repeat("x", 129), false},
				{"worker\n", false},
				{"worker\x00", false},
				{"\xff", false},
			} {
				f := fixture()
				field.set(f, tc.id)
				if got := validJobFinish(f); got != tc.ok {
					t.Fatalf("author %q validation=%v, want %v", tc.id, got, tc.ok)
				}
			}
		})
	}
}

func TestWholeJobFreeQuestionRequiresExplicitArrays(t *testing.T) {
	const common = `{"id":"question","job_id":"job","worker_id":"worker","question":"How?","state":"open","revision":1,"held_step":"","blocker_id":"wait","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"`
	for _, tc := range []struct {
		fields string
		ok     bool
	}{
		{`,"options":[],"replies":[]`, true},
		{`,"options":null,"replies":[]`, false},
		{`,"replies":[]`, false},
		{`,"options":[],"replies":null`, false},
		{`,"options":[]`, false},
	} {
		var q JobQuestion
		if err := json.Unmarshal([]byte(common+tc.fields+"}"), &q); err != nil {
			t.Fatal(err)
		}
		if got := validJobQuestions("job", []JobQuestion{q}); got != tc.ok {
			t.Fatalf("array fields %s validation=%v, want %v", tc.fields, got, tc.ok)
		}
	}
}
