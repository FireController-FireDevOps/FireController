package coordimport_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestPreparedImportedOwnershipResyncAndRollback(t *testing.T) {
	f := newImportFixture(t)
	recipient := f.workerFor(f.project, "Imported owner")
	other := f.workerFor(f.project, "Unrelated worker")
	base := "/api/v1/projects/" + f.project
	snap := func(worker, after string) string {
		t.Helper()
		path := base + "/inbox/" + worker + "/snapshot"
		if after != "" {
			path += "?assignment_after=" + url.QueryEscape(after)
		}
		result := checked[struct {
			Cursor string `json:"event_cursor"`
		}](t, f.call("GET", path, f.admin, worker, "", nil), 200)
		if result.Cursor == "" {
			t.Fatal("missing first snapshot cursor")
		}
		return result.Cursor
	}
	events := func(worker, cursor string) *httptest.ResponseRecorder {
		t.Helper()
		return f.call("GET", base+"/message-events?cursor="+url.QueryEscape(cursor)+"&include_assignments=true", f.admin, worker, "", nil)
	}
	list := func() []string {
		t.Helper()
		result := checked[struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			HasMore bool `json:"has_more"`
		}](t, f.call("GET", base+"/jobs?worker_id="+url.QueryEscape(recipient), f.admin, recipient, "", nil), 200)
		if result.HasMore {
			t.Fatal("fixture must fit one jobs page")
		}
		ids := make([]string, 0, len(result.Items))
		for _, item := range result.Items {
			ids = append(ids, item.ID)
		}
		return ids
	}
	saved, unrelated, self := snap(recipient, ""), snap(other, ""), snap(f.worker, "")
	if len(list()) != 0 {
		t.Fatal("recipient must start with no jobs")
	}
	batch := preparedBatch(recipient, 0)
	batch.Jobs[0].Status = "active"
	second := batch.Jobs[0]
	second.SourceKey = "second-job"
	batch.Jobs = append(batch.Jobs, second)
	preview := f.preview(batch)
	if _, err := f.store.DB().Exec(`CREATE TRIGGER fail_ownership_resync BEFORE INSERT ON events WHEN NEW.event_type='inbox.resync' BEGIN SELECT RAISE(ABORT,'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	before := f.snapshot(false)
	if response := f.apply(batch, preview, "owner-import"); response.Code != http.StatusInternalServerError {
		t.Fatalf("failed marker must abort import: %d %s", response.Code, response.Body)
	}
	conserved(t, before, f.snapshot(false))
	if _, err := f.store.DB().Exec("DROP TRIGGER fail_ownership_resync"); err != nil {
		t.Fatal(err)
	}
	receipt := checked[coordimport.Receipt](t, f.apply(batch, preview, "owner-import"), 200)
	if len(receipt.Mappings) != 2 {
		t.Fatal("both jobs must be imported")
	}
	conflict := events(recipient, saved)
	errorIs(t, conflict, http.StatusConflict, "resync_required")
	if !strings.Contains(conflict.Body.String(), "reconcile current worker-filtered jobs") {
		t.Fatal("assignment-aware resync must instruct ownership read", conflict.Body.String())
	}
	for worker, cursor := range map[string]string{other: unrelated, f.worker: self} {
		page := checked[core.EventPage](t, events(worker, cursor), 200)
		if len(page.Items) != 0 || page.Cursor == "" {
			t.Fatal("unrelated worker feed should not resync", page)
		}
	}
	recovered := snap(recipient, saved)
	ids := list()
	if len(ids) != len(receipt.Mappings) {
		t.Fatal("reconciled ownership missed imported job", ids)
	}
	for _, mapping := range receipt.Mappings {
		if ids[0] != mapping.JobID && ids[1] != mapping.JobID {
			t.Fatal("reconciled ownership missed mapped job", mapping)
		}
	}
	page := checked[core.EventPage](t, events(recipient, recovered), 200)
	if len(page.Items) != 0 || page.Cursor == "" {
		t.Fatal("import must not manufacture a historical assignment event", page)
	}
	after := f.snapshot(false)
	checked[coordimport.Receipt](t, f.apply(batch, preview, "owner-import"), 200)
	conserved(t, after, f.snapshot(false))
	batch.ExpectedRevision = &receipt.Revision
	unchanged := checked[coordimport.Receipt](t, f.apply(batch, f.preview(batch), "owner-import-noop"), 200)
	if unchanged.Outcome != "unchanged" {
		t.Fatal("retained import must not change ownership")
	}
	var markers, assignments int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM events WHERE event_type='inbox.resync' AND resource_id=?", recipient).Scan(&markers); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRow("SELECT count(*) FROM events WHERE event_type IN ('job.assigned','job.unassigned')").Scan(&assignments); err != nil {
		t.Fatal(err)
	}
	if markers != 1 || assignments != 0 {
		t.Fatalf("want one recipient marker and no fabricated assignments, got %d/%d", markers, assignments)
	}
	checked[core.EventPage](t, events(recipient, recovered), 200)
	f.restart()
	errorIs(t, events(recipient, saved), http.StatusConflict, "resync_required")
	assertImportSnapshot(t, f)
}
