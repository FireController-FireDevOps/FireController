package jobs_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/joblog"
)

type logPageView struct {
	Items []struct {
		ID, Kind, Body, Detail string
		WorkerID               string `json:"worker_id"`
	}
	Cursor  string
	HasMore bool `json:"has_more"`
}

func (f *questionFixture) log(job, query string) logPageView {
	f.t.Helper()
	var page logPageView
	decodeResponse(f.t, f.want(f.call("GET", "/api/v1/projects/"+f.project+"/jobs/"+job+"/log"+query, f.token, "", nil), 200, ""), &page)
	return page
}

func TestJobHistoryIsOneList(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	f.edit(job, f.asker, 200, "", map[string]any{"done_when": "People use it"})
	f.edit(job, f.builder, 200, "", map[string]any{"progress": map[string]any{"summary": "Half", "next": "The rest"}})
	f.edit(job, f.builder, 200, "", map[string]any{"title": "Not history"})
	f.edit(job, f.builder, 200, "", map[string]any{"add_blocker": map[string]any{"kind": "text", "text": "The parts to arrive"}})
	var blocker string
	if err := f.store.DB().QueryRow(`SELECT id FROM job_typed_blockers WHERE job_id=?`, job).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	f.edit(job, f.builder, 200, "", map[string]any{"clear_blocker": map[string]any{"id": blocker, "reason": "They came"}})
	f.nameUser()
	ask := f.ask(job, map[string]any{"question": "Which?", "whole_job": true})
	f.want(f.agent("PATCH", "/jobs/"+job+"/questions/"+ask, f.builder, map[string]any{"expected_revision": 1, "action": "withdraw", "text": "Not needed"}), 200, "")
	f.edit(job, f.builder, 200, "", map[string]any{"worker_id": f.asker})
	f.edit(job, f.asker, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Built", "how_checked": "Ran it"}, "what_changed": map[string]any{"size": "none"}})

	whole := f.log(job, "")
	var got []string
	for _, entry := range whole.Items {
		got = append(got, strings.Join([]string{entry.Kind, entry.Body, entry.Detail}, "|"))
	}
	want := []string{
		"status|completed|", "result|Built|Ran it", "assigned||" + f.asker,
		"question_withdrawn|Not needed|Which?", "question|Which?|",
		"wait_cleared|The parts to arrive|They came", "wait_added|The parts to arrive|",
		"update|Half|The rest", "done_when|People use it|", "created||",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("history:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Pages join up without a gap or a repeat.
	var paged []string
	for query := "?limit=3"; ; {
		page := f.log(job, query)
		for _, entry := range page.Items {
			paged = append(paged, entry.Kind)
		}
		if !page.HasMore {
			break
		}
		query = "?limit=3&cursor=" + url.QueryEscape(page.Cursor)
	}
	if len(paged) != len(want) {
		t.Fatalf("pages gave %v", paged)
	}
}

func TestJobHistoryStaysBoundedAndKeepsTheOriginalDoneWhen(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	f.edit(job, f.builder, 200, "", map[string]any{"done_when": "Original"})
	tx, err := f.store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for range 600 {
		if err := joblog.Append(t.Context(), tx, joblog.Job{Project: f.project, ID: job, Revision: 2}, "test", f.builder, "2026-12-23T00:00:00Z", joblog.Entry{Kind: joblog.Quiet}); err != nil {
			t.Fatal(err)
		}
	}
	var kept, original int
	if err := tx.QueryRow(`SELECT count(*),coalesce(sum(body='Original'),0) FROM job_log WHERE job_id=?`, job).Scan(&kept, &original); err != nil || kept != 501 || original != 1 {
		t.Fatalf("kept %d entries, original %d: %v", kept, original, err)
	}
}
