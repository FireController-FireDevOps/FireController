package jobs_test

import (
	"database/sql"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestValidateHistorySnapshotPreservesOrdinaryProgressAndMetadata(t *testing.T) {
	a, _, token, _, base := progressFixture(t)
	progressOK(t, a.call("PATCH", base, token, "archive-first", map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "First update"}}), 200)
	progressOK(t, a.call("PATCH", base, token, "archive-metadata", map[string]any{"expected_revision": 2, "title": "Revised title"}), 200)
	progressOK(t, a.call("PATCH", base, token, "archive-second", map[string]any{"expected_revision": 3, "progress": map[string]any{"summary": "Second update"}}), 200)
	progressOK(t, a.call("PATCH", base, token, "archive-metadata-again", map[string]any{"expected_revision": 4, "title": "Last title"}), 200)
	before := a.call("GET", base+"/history", token, "", nil)
	progressOK(t, before, 200)
	var page struct {
		Items []struct {
			Revision int64 `json:"revision"`
			State    struct {
				Title    string `json:"title"`
				Progress struct {
					Summary string `json:"summary"`
				} `json:"progress"`
			} `json:"state"`
		} `json:"items"`
	}
	decodeResponse(t, before, &page)
	if len(page.Items) != 5 || page.Items[4].Revision != 5 || page.Items[4].State.Title != "Last title" || page.Items[4].State.Progress.Summary != "Second update" ||
		page.Items[2].Revision != 3 || page.Items[2].State.Progress.Summary != "First update" {
		t.Fatalf("history did not preserve interleaved metadata and progress: %+v", page)
	}
	tx, err := a.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := jobs.ValidateHistorySnapshot(t.Context(), tx); err != nil {
		t.Fatalf("valid producer history did not verify: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	after := a.call("GET", base+"/history", token, "", nil)
	if after.Code != 200 || after.Body.String() != before.Body.String() {
		t.Fatal("read-only snapshot validation changed history bytes")
	}
}
