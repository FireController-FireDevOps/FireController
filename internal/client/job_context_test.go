package client_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestJobContextLeavesNotesContinuationExplicit(t *testing.T) {
	job := validCurrentJob()
	job.Checklist = client.JobChecklistSummary{Revision: 1, Total: 2, Completed: 1,
		Remaining: []client.ChecklistItem{{ID: "step", Text: "Current checklist item"}}}
	const at = "2026-10-15T12:00:00.000000000Z"
	note := func(n int) client.NoteSummary {
		return client.NoteSummary{ID: fmt.Sprintf("note-%d", n), ProjectID: job.ProjectID, JobID: job.ID,
			Kind: "source", Status: "pending", Revision: 1, CreatedAt: at, UpdatedAt: at, BodyPreview: "Ordinary work note"}
	}
	job.Notes = client.Page[client.NoteSummary]{
		Items:   []client.NoteSummary{note(6), note(5), note(4), note(3), note(2)},
		HasMore: true, Cursor: "job-notes-next",
	}
	more := client.Page[client.NoteSummary]{Items: []client.NoteSummary{note(1)}}
	var snapshots, continuations atomic.Int64
	base := "/api/v1/projects/" + job.ProjectID
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected read, got %s", r.Method)
		}
		switch r.URL.Path {
		case "/api/v1/instance":
			handshake(w)
		case base + "/jobs/" + job.ID:
			snapshots.Add(1)
			write(w, http.StatusOK, job)
		case base + "/notes":
			continuations.Add(1)
			query := r.URL.Query()
			if query.Get("job_id") != job.ID || query.Get("status") != "pending" ||
				query.Get("limit") != "1" || query.Get("cursor") != job.Notes.Cursor {
				t.Error("notes continuation lost exact selected job, status or cursor")
			}
			write(w, http.StatusOK, more)
		default:
			t.Errorf("unexpected read path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer service.Close()
	c := newClient(t, service)
	defer c.Close()
	got, err := c.Job(t.Context(), job.ID)
	if err != nil || !reflect.DeepEqual(got.Notes, job.Notes) || !reflect.DeepEqual(got.Checklist, job.Checklist) ||
		snapshots.Load() != 1 || continuations.Load() != 0 {
		t.Fatalf("job did not retain one bounded snapshot: %v, %v", got, err)
	}
	page, err := c.Notes(t.Context(), client.PageOptions{Limit: 1, Cursor: got.Notes.Cursor}, client.NoteFilter{JobID: job.ID, Status: "pending"})
	if err != nil || !reflect.DeepEqual(page, more) || snapshots.Load() != 1 || continuations.Load() != 1 {
		t.Fatalf("explicit notes continuation lost its final page: %+v, %v", page, err)
	}
}
