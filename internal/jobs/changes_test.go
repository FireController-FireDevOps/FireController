package jobs_test

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestChangesListEachNoteOnTheDayItWasWritten(t *testing.T) {
	a, project, token, worker, base := progressFixture(t)
	edit := func(key string, revision int64, fields map[string]any) client.JobReceipt {
		t.Helper()
		fields["expected_revision"] = revision
		r := a.callWorker("PATCH", base, token, worker, key, fields)
		progressOK(t, r, 200)
		var out client.JobReceipt
		decodeResponse(t, r, &out)
		return out
	}
	read := func() []jobs.Change {
		t.Helper()
		r := a.call("GET", "/api/v1/projects/"+project+"/changes", token, "", nil)
		progressOK(t, r, 200)
		var out jobs.Changes
		decodeResponse(t, r, &out)
		if out.ProjectID != project || out.Days != 14 || out.Items == nil {
			t.Fatalf("changes = %+v", out)
		}
		return out.Items
	}
	note := map[string]any{"expected_revision": 0, "title": "Backups finish sooner", "body": "They take 5 minutes instead of 50."}

	if got := edit("first", 1, map[string]any{"what_changed": note}); got.Revision != 2 || got.Outcome != "updated" {
		t.Fatalf("note-only edit = %+v", got)
	}
	first := read()
	if len(first) != 1 || first[0].Title != note["title"] || first[0].Body != note["body"] {
		t.Fatalf("first = %+v", first)
	}
	// The same title corrects the text and keeps its date.
	fixed := map[string]any{"expected_revision": 1, "title": "Backups finish sooner", "body": "They take 6 minutes instead of 50."}
	edit("correct", 2, map[string]any{"what_changed": fixed})
	if got := edit("same", 3, map[string]any{"what_changed": map[string]any{"expected_revision": 2, "title": fixed["title"], "body": fixed["body"]}}); got.Outcome != "unchanged" || got.Revision != 3 {
		t.Fatalf("repeated note = %+v", got)
	}
	if items := read(); len(items) != 1 || items[0].At != first[0].At || items[0].Body != fixed["body"] {
		t.Fatalf("corrected = %+v, first = %+v", items, first)
	}
	if got := edit("first", 1, map[string]any{"what_changed": note}); got.Revision != 2 || got.Outcome != "updated" {
		t.Fatalf("same-key replay = %+v", got)
	}
	if got := read(); len(got) != 1 || got[0].Body != fixed["body"] {
		t.Fatalf("replayed stale note changed history = %+v", got)
	}
	if r := a.callWorker("PATCH", base, token, worker, "stale", map[string]any{"expected_revision": 1, "what_changed": note}); r.Code != 409 {
		t.Fatalf("stale new key = %d %s", r.Code, r.Body)
	}
	// A new title is a further change from the same job; the first one stays.
	edit("second", 3, map[string]any{"status": "completed", "what_changed": map[string]any{"expected_revision": 2, "title": "Backups retry", "body": "A failed one runs again."}})
	if items := read(); len(items) != 2 || items[0].Title != "Backups retry" || items[1].Body != fixed["body"] {
		t.Fatalf("second = %+v", items)
	}
	if s := summaryRead(t, a, base, token); s.Revision != 3 || s.JobRevision != 4 || s.Title != "Backups retry" {
		t.Fatalf("summary = %+v", s)
	}
	edit("withdraw", 4, map[string]any{"what_changed": map[string]any{"expected_revision": 3, "title": "", "body": ""}})
	if items := read(); len(items) != 0 {
		t.Fatalf("withdrawn notes listed: %+v", items)
	}

	for _, bad := range []map[string]any{{}, {"title": ""}, {"body": ""}, {"title": "Only a title", "body": ""}, {"title": strings.Repeat("x", 241), "body": "Text"}} {
		if r := a.call("PATCH", base, token, "bad", map[string]any{"expected_revision": 5, "what_changed": bad}); r.Code != 400 {
			t.Fatalf("invalid note = %d %s", r.Code, r.Body)
		}
	}
	for _, days := range []string{"0", "31", "x"} {
		if r := a.call("GET", "/api/v1/projects/"+project+"/changes?days="+days, token, "", nil); r.Code != 400 {
			t.Fatalf("days=%s = %d", days, r.Code)
		}
	}
}
