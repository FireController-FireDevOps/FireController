package jobs_test

import (
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

type closingView struct {
	jobValue
	ClosedAs   string `json:"closed_as"`
	DropReason string `json:"drop_reason"`
	Finish     struct {
		ClosedAs    string `json:"closed_as"`
		WhatChanged string `json:"what_changed"`
		Dropped     *struct {
			Reason, Note string
			ReplacedBy   string `json:"replaced_by"`
			WorkerID     string `json:"worker_id"`
		}
	}
}

// closingRead reads as a client that knows how jobs close.
func (f *questionFixture) closingRead(path string, out any) {
	f.t.Helper()
	path = "/api/v1/projects/" + f.project + path
	if plain := f.call("GET", path, f.token, "", nil); strings.Contains(plain.Body.String(), `"closed_as"`) || strings.Contains(plain.Body.String(), `"size"`) {
		f.t.Fatal("a client that did not ask got how jobs closed")
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer "+f.token)
	r.Header.Set("X-FC-Job-Finish", "1")
	r.Header.Set("X-FC-Job-Closing", "1")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	decodeResponse(f.t, f.want(w, 200, ""), out)
}

func (f *questionFixture) closing(job string) closingView {
	f.t.Helper()
	var out closingView
	f.closingRead("/jobs/"+job, &out)
	return out
}

func (f *questionFixture) changes() []jobs.Change {
	f.t.Helper()
	var out jobs.Changes
	f.closingRead("/changes", &out)
	return out.Items
}

func TestDoneNeedsAResultAndAPick(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	result := map[string]any{"delivered": "Built"}
	entry := func(fields ...string) map[string]any {
		out := map[string]any{}
		for i := 0; i < len(fields); i += 2 {
			out[fields[i]] = fields[i+1]
		}
		return out
	}
	refused := func(missing, given string, body map[string]any) {
		t.Helper()
		body["status"], body["expected_revision"] = "completed", f.closing(job).Revision
		got := f.want(f.agent("PATCH", "/jobs/"+job, f.builder, body), 409, "closing_incomplete").Body.String()
		if !strings.Contains(got, missing) || given != "" && strings.Contains(got, given) {
			t.Fatalf("the refusal must name what is missing: %s", got)
		}
	}
	refused("with delivered", "", map[string]any{})
	refused("what_changed", "", map[string]any{})
	refused("what_changed", "with delivered", map[string]any{"result": result})
	refused("with delivered", "what_changed", map[string]any{"what_changed": entry("size", "none")})
	f.edit(job, f.builder, 409, "change_size_required", map[string]any{"what_changed": entry("title", "Faster", "body", "It is.")})
	f.edit(job, f.builder, 409, "change_body_required", map[string]any{"what_changed": entry("title", "Faster", "size", "big")})
	for _, bad := range []map[string]any{entry("size", "small"), entry("size", "none", "title", "Faster"), entry("title", "Faster", "body", "It is.", "size", "huge")} {
		f.edit(job, f.builder, 400, "validation_failed", map[string]any{"what_changed": bad})
	}

	// An entry written before the job closes is the pick.
	f.edit(job, f.builder, 200, "", map[string]any{"what_changed": entry("title", "Faster", "size", "small")})
	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed", "result": result})
	if v := f.closing(job); v.Status != "completed" || v.Finish.ClosedAs != "done" || v.Finish.WhatChanged != "small" {
		t.Fatalf("done: %+v", v)
	}
	// The pick can move later, without writing the entry again.
	before := f.changes()
	f.edit(job, f.asker, 409, "change_body_required", map[string]any{"what_changed": entry("title", "Faster", "size", "big")})
	f.edit(job, f.asker, 200, "", map[string]any{"what_changed": entry("title", "Faster", "body", "It is.", "size", "big")})
	f.edit(job, f.asker, 200, "", map[string]any{"what_changed": entry("title", "Faster", "size", "small")})
	revision := f.closing(job).Revision
	f.edit(job, f.asker, 200, "", map[string]any{"what_changed": entry("title", "Faster", "size", "small")})
	after := f.changes()
	if len(before) != 1 || before[0].Body != "Faster" || len(after) != 1 || after[0].Size != "small" || after[0].Body != "It is." || after[0].At != before[0].At || f.closing(job).Revision != revision {
		t.Fatalf("moved: %+v, then %+v", before, after)
	}
	f.edit(job, f.asker, 200, "", map[string]any{"what_changed": entry("size", "none")})
	if v := f.closing(job); v.Finish.WhatChanged != "none" || len(f.changes()) != 0 {
		t.Fatalf("nothing to see: %+v", v.Finish)
	}
	// Reopening asks again.
	f.edit(job, f.builder, 200, "", map[string]any{"status": "active"})
	if v := f.closing(job); v.Finish.ClosedAs != "" || v.Finish.WhatChanged != "" {
		t.Fatalf("reopened: %+v", v.Finish)
	}
	f.edit(job, f.builder, 409, "closing_incomplete", map[string]any{"status": "completed"})
}

func TestDroppedNeedsAReason(t *testing.T) {
	f := newQuestionFixture(t)
	next, job, waiting := f.job(f.asker, "active"), f.job(f.builder, "active"), f.job(f.asker, "active")
	for _, bad := range []map[string]any{
		{}, {"reason": "bored"}, {"reason": "other"}, {"reason": "replaced"}, {"reason": "redundant", "replaced_by": next},
	} {
		f.edit(job, f.builder, 400, "validation_failed", map[string]any{"dropped": bad})
	}
	why := map[string]any{"reason": "redundant"}
	f.edit(job, f.builder, 400, "validation_failed", map[string]any{"dropped": why, "result": map[string]any{"delivered": "Built"}})
	f.edit(job, f.builder, 400, "validation_failed", map[string]any{"dropped": why, "what_changed": map[string]any{"title": "Faster", "size": "small"}})
	f.edit(job, f.builder, 400, "validation_failed", map[string]any{"dropped": map[string]any{"reason": "replaced", "replaced_by": job}})
	f.edit(job, f.builder, 409, "replacement_not_found", map[string]any{"dropped": map[string]any{"reason": "replaced", "replaced_by": "job_missing"}})

	// What the user approved can't be dropped quietly, and a needed check can.
	f.edit(job, f.builder, 200, "", map[string]any{"approved_work": "Part 2", "needs_check": true, "done_when": "Done"})
	f.edit(waiting, f.asker, 200, "", map[string]any{"add_blocker": map[string]any{"kind": "job", "job_id": job}})
	f.edit(job, f.builder, 409, "approved_work_left", map[string]any{"dropped": why})
	f.edit(job, f.builder, 200, "", map[string]any{"approved_work": "", "dropped": map[string]any{"reason": "replaced", "replaced_by": next, "note": "It does both."}})
	v := f.closing(job)
	if d := v.Finish.Dropped; v.Status != "completed" || v.Finish.ClosedAs != "dropped" || v.Finish.WhatChanged != "" || d == nil || d.Reason != "replaced" || d.ReplacedBy != next || d.Note != "It does both." || d.WorkerID != f.builder {
		t.Fatalf("dropped: %+v", v)
	}
	if entries := f.log(job, "").Items; entries[0].Kind != "approved" && entries[0].Kind != "dropped" || entries[1].Kind == "status" || entries[0].Kind == "status" {
		t.Fatalf("history: %+v", entries[:2])
	}
	// The job that waited for it is told, and by what it was replaced.
	if f.closing(waiting).Status != "active" || f.messages(f.asker, "was dropped: "+job+", replaced by job "+next) != 1 {
		t.Fatal("a job waiting for a dropped one was not told")
	}
	var list struct{ Items []closingView }
	f.closingRead("/jobs?status=completed", &list)
	if len(list.Items) != 1 || list.Items[0].ClosedAs != "dropped" || list.Items[0].DropReason != "replaced" {
		t.Fatalf("list: %+v", list.Items)
	}
	f.edit(job, f.builder, 409, "job_closed", map[string]any{"dropped": why})
	f.edit(job, f.builder, 409, "job_dropped", map[string]any{"what_changed": map[string]any{"title": "Faster", "size": "small"}})

	// Work that is on What changed went live, so the job was not dropped.
	f.edit(next, f.asker, 200, "", map[string]any{"what_changed": map[string]any{"title": "Faster", "size": "small"}})
	f.edit(next, f.asker, 409, "change_listed", map[string]any{"dropped": why})
	f.edit(next, f.asker, 200, "", map[string]any{"dropped": why, "what_changed": map[string]any{"size": "none"}})
	if len(f.changes()) != 0 {
		t.Fatal("a dropped job is on What changed")
	}
}

func TestClosedJobsListTheLatestClosedFirst(t *testing.T) {
	f := newQuestionFixture(t)
	closed := func(query string) (ids []string, cursor string) {
		t.Helper()
		var page struct {
			Items  []closingView
			Cursor string
		}
		f.closingRead("/jobs?status=completed"+query, &page)
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		return ids, page.Cursor
	}
	drop := func(job string) {
		t.Helper()
		f.edit(job, f.asker, 200, "", map[string]any{"dropped": map[string]any{"reason": "not_needed"}})
	}
	jobIDs := make([]string, 5)
	for i := range jobIDs {
		jobIDs[i] = f.job(f.builder, "active")
	}
	other := f.job(f.asker, "active")
	for _, i := range []int{3, 0, 4, 1, 2} {
		drop(jobIDs[i])
	}
	drop(other)
	// Closing again counts, and an edit to a closed job doesn't.
	f.edit(jobIDs[0], f.asker, 200, "", map[string]any{"status": "active"})
	drop(jobIDs[0])
	f.edit(jobIDs[3], f.asker, 200, "", map[string]any{"title": "Renamed"})
	want := []string{jobIDs[0], other, jobIDs[2], jobIDs[1], jobIDs[4], jobIDs[3]}
	if got, _ := closed(""); !slices.Equal(got, want) {
		t.Fatalf("closed jobs: %v, want %v", got, want)
	}
	var paged []string
	for query := "&limit=2"; ; {
		ids, cursor := closed(query)
		paged = append(paged, ids...)
		if cursor == "" {
			break
		}
		query = "&limit=2&cursor=" + url.QueryEscape(cursor)
	}
	if !slices.Equal(paged, want) {
		t.Fatalf("paged: %v, want %v", paged, want)
	}
	if got, _ := closed("&worker_id=" + f.asker); !slices.Equal(got, []string{other}) {
		t.Fatalf("one worker's closed jobs: %v", got)
	}
	// An imported job has no events, so its last edit places it.
	if _, err := f.store.DB().Exec(`DELETE FROM events WHERE resource_id=?`, jobIDs[4]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`UPDATE jobs SET updated_at='2026-01-02T03:04:05Z' WHERE id=?`, jobIDs[4]); err != nil {
		t.Fatal(err)
	}
	if got, _ := closed(""); got[5] != jobIDs[4] {
		t.Fatalf("an old imported job isn't last: %v", got)
	}
}

// Jobs closed before this say nothing about how, and their entries stay big.
func TestClosingUpgradeLeavesClosedJobsAlone(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Built"}, "what_changed": map[string]any{"title": "Faster", "size": "small"}})
	for _, statement := range []string{`DROP TABLE job_visitors`, `DROP TABLE reply_pushes`, `DROP TABLE job_files`, `DROP INDEX job_change_entries_recent`, dropFinishClosing, dropChangeSize, `UPDATE metadata SET value='23' WHERE key='schema:jobs'`} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), f.store.DB()); err != nil || !match {
		t.Fatalf("upgraded schema differs from baseline: %v", err)
	}
	if v := f.closing(job); v.Status != "completed" || v.Finish.ClosedAs != "" || v.Finish.WhatChanged != "big" {
		t.Fatalf("older job: %+v", v)
	}
	if items := f.changes(); len(items) != 1 || items[0].Size != "big" {
		t.Fatalf("older entries: %+v", items)
	}
}

func TestJobListReadsStatusAndWorkTogether(t *testing.T) {
	f := newQuestionFixture(t)
	id := f.job(f.builder, "active")
	// Repeatedly close and reopen this job while the browser reads its list.
	// Only an unfinished job can have a current work state.
	done := make(chan error, 1)
	stop := make(chan struct{})
	started := make(chan struct{})
	go func() {
		for n := 0; ; n++ {
			_, err := f.store.DB().ExecContext(t.Context(), `UPDATE jobs SET status=CASE status WHEN 'active' THEN 'completed' ELSE 'active' END,revision=revision+1 WHERE id=?`, id)
			if n == 0 {
				close(started)
			}
			if err != nil {
				done <- err
				return
			}
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
		}
	}()
	defer func() {
		close(stop)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	<-started
	for range 30 {
		var page struct {
			Items []struct {
				ID, Status string
				Work       *struct{ State string }
			}
		}
		f.closingRead("/jobs", &page)
		if len(page.Items) != 1 || page.Items[0].ID != id {
			t.Fatalf("missing job: %+v", page.Items)
		}
		job := page.Items[0]
		if (job.Status == "completed") != (job.Work == nil) {
			t.Fatalf("mixed snapshots: status %s, work %+v", job.Status, job.Work)
		}
	}
}
