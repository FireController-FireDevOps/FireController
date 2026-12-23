package coordimport_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Imported jobs emit no historical job.assigned events, so an assignee's
// assignment-aware cursor must be invalidated once instead.
func TestPreparedImportedOwnershipInvalidatesAssigneeCursor(t *testing.T) {
	f := newImportFixture(t)
	recipient := f.workerFor(f.project, "Imported owner")
	other := f.workerFor(f.project, "Unrelated worker")
	base := "/api/v1/projects/" + f.project
	snap := func(worker string) string {
		t.Helper()
		result := checked[struct {
			Cursor string `json:"event_cursor"`
		}](t, f.call("GET", base+"/inbox/"+worker+"/snapshot", f.admin, worker, "", nil), 200)
		if result.Cursor == "" {
			t.Fatal("missing snapshot cursor")
		}
		return result.Cursor
	}
	events := func(worker, cursor string) *httptest.ResponseRecorder {
		t.Helper()
		return f.call("GET", base+"/message-events?cursor="+url.QueryEscape(cursor)+"&include_assignments=true", f.admin, worker, "", nil)
	}
	saved, unrelated, self := snap(recipient), snap(other), snap(f.worker)
	batch := preparedBatch(recipient, 0)
	second := batch.Jobs[0]
	second.SourceKey = "second-job"
	batch.Jobs = append(batch.Jobs, second)
	receipt := checked[coordimport.Receipt](t, f.apply(batch, f.preview(batch), "owner-import"), 200)
	if len(receipt.Mappings) != 2 {
		t.Fatal("both jobs must be imported")
	}
	errorIs(t, events(recipient, saved), http.StatusConflict, "resync_required")
	for _, worker := range []struct{ id, cursor string }{{other, unrelated}, {f.worker, self}} {
		page := checked[core.EventPage](t, events(worker.id, worker.cursor), 200)
		if len(page.Items) != 0 {
			t.Fatalf("worker %s received unrelated import events: %+v", worker.id, page.Items)
		}
	}
	var markers int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events WHERE event_type='inbox.resync'`).Scan(&markers); err != nil {
		t.Fatal(err)
	}
	if markers != 1 {
		t.Fatalf("one assignee needs exactly one marker, got %d", markers)
	}
}
