package projectmap_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
)

func TestMapImportOmittedBindingMustMatchApprovedRevision(t *testing.T) {
	f := setup(t)
	initial := importDocument()
	omitted := initial.Entries[0]
	omitted.SourceKey = "omitted-track"
	omitted.Entry.Title = "Originally approved track"
	initial.Entries = append(initial.Entries, omitted)
	f.applyImport(f.previewImport(initial), "approved-pair")
	approved := f.importRecord(1).Mappings[1]
	selected := importDocument()
	selected.Source.Snapshot = "temporarily omitted"
	f.applyImport(f.previewImport(selected), "omit-approved-track")
	selected.Source.Snapshot = "return approved track"
	selected.Entries = []projectmap.ImportItem{omitted}
	fresh := f.previewImport(selected)
	if !fresh.Ready || fresh.Plan[0].Action != "unchanged" || fresh.Plan[0].EntryID != approved.EntryID {
		t.Fatal(fresh)
	}
	// Simulate damaged stored metadata after a legitimate manual edit.
	// Preview and apply may not invent provenance for the opened revision.
	modified := omitted.Entry
	modified.Title = "Manually updated track"
	expect(t, f.replace(approved.EntryID, "manual-rename", approved.EntryRevision, modified), http.StatusOK)
	selected.Entries[0].Entry = modified
	conflict := f.previewImport(selected)
	if conflict.Ready || conflict.Plan[0].Reason != "entry_changed" {
		t.Fatal(conflict)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE project_map_import_items SET entry_revision=? WHERE project_id=? AND source_key=? AND item_key=?`, approved.EntryRevision+1, f.project, selected.Source.Key, omitted.SourceKey); err != nil {
		t.Fatal(err)
	}
	before := f.importState()
	expect(t, f.call("POST", f.importPath()+"/preview", f.admin, "", selected), http.StatusServiceUnavailable)
	expect(t, f.call("POST", f.importPath(), f.admin, "damaged-binding", projectmap.ImportApplyRequest{Document: fresh.Document, PreviewSHA256: fresh.PreviewSHA256}), http.StatusServiceUnavailable)
	if !reflect.DeepEqual(before, f.importState()) {
		t.Fatal("invalid binding changed retained rows, receipts, or events")
	}
}

func TestMapImportSnapshotRejectsOmittedItemWithoutCatalog(t *testing.T) {
	f := setup(t)
	doc := importDocument()
	omitted := doc.Entries[0]
	omitted.SourceKey = "prior-catalog-item"
	omitted.Entry.Title = "Item retained only in prior source document"
	doc.Entries = append(doc.Entries, omitted)
	f.applyImport(f.previewImport(doc), "snapshot-catalog-initial")
	doc.Entries = doc.Entries[:1]
	doc.Source.Snapshot = "approved omission"
	f.applyImport(f.previewImport(doc), "snapshot-catalog-omission")
	if err := f.validate(); err != nil {
		t.Fatal("valid omitted-item inventory rejected", err)
	}
	// Backup inventory calls this validator before recovered state can be used.
	// Model a damaged archived database, without exercising any live mutation.
	for _, table := range []string{"project_map_import_approvals", "project_map_import_items", "project_map_import_identities"} {
		if _, err := f.store.DB().ExecContext(t.Context(), "DELETE FROM "+table+" WHERE project_id=? AND source_key=? AND item_key=?", f.project, doc.Source.Key, omitted.SourceKey); err != nil {
			t.Fatal(err)
		}
	}
	before := f.importState()
	if err := f.validate(); err == nil {
		t.Fatal("backup validation accepted missing historical-item catalog")
	}
	if !reflect.DeepEqual(before, f.importState()) {
		t.Fatal("snapshot validation modified the damaged inventory")
	}
}

func TestMappedImportRequiresExactCurrentImmutableState(t *testing.T) {
	f := setup(t)
	doc := importDocument()
	f.applyImport(f.previewImport(doc), "mapped-current-original")
	binding := f.importRecord(1).Mappings[0]
	doc.Entries[0].Entry.Title = "A valid manual title"
	expect(t, f.replace(binding.EntryID, "mapped-current-manual", binding.EntryRevision, doc.Entries[0].Entry), http.StatusOK)
	doc.Entries[0].ExpectedRevision = binding.EntryRevision + 1
	doc.Source.Snapshot = "capture manual revision"
	preview := f.previewImport(doc)
	if !preview.Ready || preview.Plan[0].Action != "unchanged" {
		t.Fatal(preview)
	}
	_, err := f.store.DB().ExecContext(t.Context(), `UPDATE project_map_entry_history SET state_json=json_set(state_json,'$.title','Other retained title') WHERE project_id=? AND entry_id=? AND revision=?`, f.project, binding.EntryID, doc.Entries[0].ExpectedRevision)
	if err != nil {
		t.Fatal(err)
	}
	before := f.importState()
	expect(t, f.call("POST", f.importPath()+"/preview", f.admin, "", doc), http.StatusServiceUnavailable)
	expect(t, f.call("POST", f.importPath(), f.admin, "mapped-current-invalid", projectmap.ImportApplyRequest{Document: preview.Document, PreviewSHA256: preview.PreviewSHA256}), http.StatusServiceUnavailable)
	if !reflect.DeepEqual(before, f.importState()) {
		t.Fatal("corrupt history changed the import inventory")
	}
}

func TestImportRequiresExactLiveCaptureTimestamps(t *testing.T) {
	f := setup(t)
	doc := importDocument()
	f.applyImport(f.previewImport(doc), "capture-timestamp-initial")
	m := f.importRecord(1).Mappings[0]
	doc.Source.Snapshot = "follow-up approval"
	original := f.previewImport(doc)
	if !original.Ready || original.Plan[0].Action != "unchanged" {
		t.Fatal(original)
	}
	db := f.store.DB()
	var stamp string
	if err := db.QueryRowContext(t.Context(), `SELECT created_at FROM project_map_entry_history WHERE project_id=? AND entry_id=? AND revision=?`, f.project, m.EntryID, m.EntryRevision).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatal(err)
	}
	// The history row is independently canonical, but no longer agrees with the live row.
	other := at.Add(time.Hour).Format(time.RFC3339Nano)
	if _, err := db.ExecContext(t.Context(), `UPDATE project_map_entry_history SET created_at=?, state_json=json_set(state_json,'$.created_at',?,'$.updated_at',?) WHERE project_id=? AND entry_id=? AND revision=?`, other, other, other, f.project, m.EntryID, m.EntryRevision); err != nil {
		t.Fatal(err)
	}
	before := f.importState()
	expect(t, f.call("POST", f.importPath()+"/preview", f.admin, "", doc), 503)
	expect(t, f.call("POST", f.importPath(), f.admin, "capture-timestamp-refusal", projectmap.ImportApplyRequest{Document: original.Document, PreviewSHA256: original.PreviewSHA256}), 503)
	if !reflect.DeepEqual(before, f.importState()) {
		t.Fatal("invalid capture changed state")
	}
}

func TestReturningImportRejectsMissingApprovalSourceHistory(t *testing.T) {
	f := setup(t)
	doc := importDocument()
	other := doc.Entries[0]
	other.SourceKey = "omitted-approval"
	other.Entry.Title = "Omitted after approval"
	doc.Entries = append(doc.Entries, other)
	f.applyImport(f.previewImport(doc), "source-binding-first")
	doc.Source.Snapshot = "omission"
	doc.Entries = doc.Entries[:1]
	f.applyImport(f.previewImport(doc), "source-binding-next")
	doc.Source.Snapshot = "return"
	doc.Entries = append(doc.Entries, other)
	if preview := f.previewImport(doc); !preview.Ready || preview.Plan[1].Action != "unchanged" {
		t.Fatal(preview)
	}
	// A present archived row with changed bytes cannot borrow the exact
	// first/latest binding from the independently stored indexes.
	var canonical string
	if err := f.store.DB().QueryRow(`SELECT record_json FROM project_map_import_history WHERE project_id=? AND source_key=? AND revision=1`, f.project, doc.Source.Key).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	var changed projectmap.ImportRecord
	if err := json.Unmarshal([]byte(canonical), &changed); err != nil {
		t.Fatal(err)
	}
	changed.Document.Source.Snapshot = "different archived snapshot"
	changedCanonical, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectmap.DecodeImportRecordForTest(string(changedCanonical)); err != nil || string(changedCanonical) == canonical {
		t.Fatalf("fixture must change the raw record but still satisfy its canonical decoder: %v", err)
	}
	for _, damage := range []string{`{}`, canonical + " ", string(changedCanonical)} {
		if _, err := f.store.DB().Exec(`UPDATE project_map_import_history SET record_json=? WHERE project_id=? AND source_key=? AND revision=1`, damage, f.project, doc.Source.Key); err != nil {
			t.Fatal(err)
		}
		expect(t, f.call("POST", f.importPath()+"/preview", f.admin, "", doc), 503)
		if err := f.validate(); err == nil {
			t.Fatal("damaged source record accepted by snapshot inspection")
		}
	}
	if _, err := f.store.DB().Exec(`UPDATE project_map_import_history SET record_json=? WHERE project_id=? AND source_key=? AND revision=1`, canonical, f.project, doc.Source.Key); err != nil {
		t.Fatal(err)
	}
	if preview := f.previewImport(doc); !preview.Ready {
		t.Fatal("restored original bytes did not restore approval", preview)
	}
	conn, err := f.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(t.Context(), `PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	result, err := conn.ExecContext(t.Context(), `DELETE FROM project_map_import_history WHERE project_id=? AND source_key=? AND revision=1`, f.project, doc.Source.Key)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err = conn.ExecContext(t.Context(), `PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	expect(t, f.call("POST", f.importPath()+"/preview", f.admin, "", doc), 503)
}
