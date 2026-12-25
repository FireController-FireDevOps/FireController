package mcpadapter_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/search"
)

func TestSearchAndWhatChangedMCP(t *testing.T) {
	f := mutationFixture(t, reviews.EnsureSchema)
	index := search.New(f.store, t.TempDir())
	index.Register(f.handler.(*http.ServeMux))
	service := httptest.NewServer(f.handler)
	defer service.Close()
	binding := localContext()
	binding.ServerURL = service.URL
	binding.InstanceID = f.store.InstanceID()
	binding.ProjectID = f.project
	binding.WorkerID = f.sender
	path := profiles(t, map[string]profile.Context{"chosen": binding}, f.credential)
	session := connect(t, adapter(t, path, "chosen"), "")
	var job client.JobReceipt
	decodeResult(t, call(t, session, "jobs_create", map[string]any{"idempotency_key": "search-setup", "title": "Quokka searchable"}), &job)
	request := map[string]any{"job_id": job.ID, "idempotency_key": "note-once", "expected_revision": 1, "what_changed": map[string]any{"expected_revision": 0, "title": "Shipped", "body": "Private draft not copied"}}
	var first, replay client.JobReceipt
	decodeResult(t, call(t, session, "job_update", request), &first)
	decodeResult(t, call(t, session, "job_update", request), &replay)
	if first != replay || first.Revision != 2 {
		t.Fatal(first, replay)
	}
	var changes client.JobChanges
	decodeResult(t, call(t, session, "job_changes_list", map[string]any{"days": 7}), &changes)
	if len(changes.Items) != 1 || changes.Items[0].Title != "Shipped" || changes.Days != 7 {
		t.Fatal(changes)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := index.Run(ctx)
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		result := call(t, session, "project_search", map[string]any{"query": "quokka", "kind": "job", "limit": 1})
		if !result.IsError {
			var got client.SearchResults
			decodeResult(t, result, &got)
			if len(got.Items) == 1 && got.Items[0].ID == job.ID {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("search not indexed")
		}
		time.Sleep(30 * time.Millisecond)
	}
	for _, bad := range []map[string]any{{"title": "only"}, {"title": nil, "body": ""}, {"body": ""}} {
		invalid := map[string]any{"job_id": job.ID, "idempotency_key": "invalid-pair", "expected_revision": 2, "what_changed": bad}
		if r := call(t, session, "job_update", invalid); !r.IsError {
			t.Fatal("accepted incomplete pair")
		}
	}
}
