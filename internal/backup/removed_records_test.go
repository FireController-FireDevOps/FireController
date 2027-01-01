package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
)

//go:embed testdata/removed-records.sql
var removedRecords string

// Real databases may hold these historical records independent of the writers.
// Backups must keep carrying them unchanged and keep refusing damaged ones.
func removedRecordsFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := newRestoreFixture(t)
	for _, ensure := range []func(context.Context, *core.Store) error{projectmap.EnsureSchema, coordimport.EnsureSchema,
		historycollect.EnsureSchema} {
		if err := ensure(t.Context(), f.store); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := f.store.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`PRAGMA defer_foreign_keys=ON;` + removedRecords); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Diagnose fixture errors against the real read-only domain validators before
	// a bundle-level generic backup_invalid can hide which fixture domain failed.
	check, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer check.Rollback()
	for _, validator := range []struct {
		name     string
		validate func() error
	}{
		{"history collection", func() error { return historycollect.ValidateSnapshot(t.Context(), check) }},
		{"coordination import", func() error { return coordimport.ValidateSnapshot(t.Context(), check) }},
		{"inbox", func() error { return inbox.ValidateSnapshot(t.Context(), check) }},
		{"project map", func() error { return projectmap.ValidateSnapshot(t.Context(), check) }},
	} {
		if err := validator.validate(); err != nil {
			t.Fatalf("invalid synthetic %s fixture: %v", validator.name, err)
		}
	}
	return f
}

func TestRemovedFeatureRecordsSurviveBackupAndRestore(t *testing.T) {
	f := removedRecordsFixture(t)
	if _, err := f.store.DB().Exec(`CREATE INDEX retained_message_source_lookup ON coordination_import_messages(source)`); err != nil {
		t.Fatal(err)
	}
	bundle := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "restored")
	summary, err := Restore(t.Context(), bundle.Path, target)
	if err != nil {
		t.Fatal(err)
	}
	if summary.State != "inactive" || summary.SourceInstanceID != f.store.InstanceID() || summary.InstanceID == summary.SourceInstanceID {
		t.Fatalf("unexpected restore custody: %+v", summary)
	}
	restored, err := openSnapshot(t.Context(), filepath.Join(target, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	for _, table := range []string{
		"history_collections", "history_collection_pages", "history_collection_seen",
		"coordination_import_state", "coordination_import_batches", "coordination_import_records", "coordination_import_messages",
		"project_map_import_sources", "project_map_import_history", "project_map_import_items", "project_map_import_identities",
		"project_map_import_approvals", "project_map_import_membership", "project_map_import_approval_history",
		"project_map_import_source_proofs", "project_map_import_initial_captures", "project_map_import_first_captures", "project_map_import_latest_occurrences",
		"jobs", "job_history", "job_checkpoints", "job_progress", "job_progress_history", "inbox_messages", "inbox_conversations", "inbox_recipient_state", "inbox_worker_creation", "events", "projects", "workers", "project_handles", "project_map_entries", "project_map_entry_history",
	} {
		query := `SELECT * FROM ` + table
		kept := restoreRows(t, restored, query)
		if len(kept) == 0 || !reflect.DeepEqual(kept, restoreRows(t, f.store.DB(), query)) {
			t.Fatalf("%s changed", table)
		}
	}
}

func TestImportedJobMappingSurvivesLaterEdits(t *testing.T) {
	f := removedRecordsFixture(t)
	var project, id, worker string
	var rev int64
	if err := f.store.DB().QueryRow(`SELECT j.project_id,j.id,j.worker_id,j.revision
		FROM jobs j JOIN coordination_import_records m ON m.project_id=j.project_id AND m.job_id=j.id`).Scan(&project, &id, &worker, &rev); err != nil {
		t.Fatal(err)
	}
	f.worker = worker
	f.request(t, "PATCH", "/api/v1/projects/"+project+"/jobs/"+id, map[string]any{"expected_revision": rev, "title": "Edited after import"})
	bundle := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
}

func TestRemovedFeatureRecordsRefuseDamage(t *testing.T) {
	f := removedRecordsFixture(t)
	copyBundle := historyInventoryBundleCopies(restoreBundle(t, f))
	rehash := func(table, column, hash, where, old, new string) string {
		t.Helper()
		var body string
		if err := f.store.DB().QueryRow(`SELECT ` + column + ` FROM ` + table + ` WHERE ` + where).Scan(&body); err != nil {
			t.Fatal(err)
		}
		changed := strings.Replace(body, old, new, 1)
		if changed == body {
			t.Fatal("damage did not change ", table)
		}
		sum := sha256.Sum256([]byte(changed))
		return `UPDATE ` + table + ` SET ` + column + `='` + strings.ReplaceAll(changed, `'`, `''`) + `',` + hash + `='` + hex.EncodeToString(sum[:]) + `' WHERE ` + where
	}
	refused := func(name, change string) {
		t.Run(name, func(t *testing.T) {
			bundle := copyBundle(t)
			mutateBundleSQL(t, bundle.Path, change)
			_, err := Inspect(t.Context(), bundle.Path)
			backupCode(t, err, "backup_invalid")
			target := filepath.Join(t.TempDir(), "refused")
			_, err = Restore(t.Context(), bundle.Path, target)
			backupCode(t, err, "backup_invalid")
			if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("restore created destination despite corruption: %v", err)
			}
		})
	}
	schema := func(table, old, new string) string {
		return `PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=replace(sql,'` + old + `','` + new + `') WHERE name='` + table + `'; PRAGMA writable_schema=OFF`
	}

	paused := ` WHERE state='paused'`
	refused("history/other-project", `UPDATE history_collection_pages SET project_id='another-project' WHERE sequence=1`)
	refused("history/missing-page", `DELETE FROM history_collection_seen WHERE page_id IN (SELECT id FROM history_collection_pages WHERE sequence=1); DELETE FROM history_collection_pages WHERE sequence=1`)
	refused("history/seen", `UPDATE history_collection_seen SET record_id='999' WHERE record_id='201'`)
	refused("history/checkpoint", `UPDATE history_collections SET position_json=json_set(position_json,'$.page',3)`+paused)
	refused("history/page-count", `UPDATE history_collections SET page_count=page_count+1`+paused)
	refused("history/record-count", `UPDATE history_collections SET record_count=record_count+1`+paused)
	refused("history/completed-early", `UPDATE history_collections SET state='completed',reason=''`+paused)
	refused("history/body-hash", `UPDATE history_collection_pages SET body_sha256='`+strings.Repeat("0", 64)+`' WHERE sequence=2`)
	refused("history/rehashed-body", rehash("history_collection_pages", "body_json", "body_sha256", `id=(SELECT min(id) FROM history_collection_pages WHERE sequence=2)`, `"repository_id":992`, `"repository_id":993`))
	other := strings.Repeat("0", 64)
	completed := `(SELECT id FROM history_collections WHERE state='completed')`
	refused("history/page-reader", `UPDATE history_collection_pages SET reader_fingerprint='`+other+`' WHERE sequence=1 AND collection_id=`+completed)
	refused("history/revision", `UPDATE history_collections SET revision=1 WHERE state='completed'`)
	refused("history/index", `DROP INDEX history_collection_pending`)
	refused("history/schema", schema("history_collection_pages", "body_json TEXT NOT NULL", "body_json TEXT"))

	refused("jobs/missing-mapping", `DELETE FROM coordination_import_records`)
	refused("jobs/source-hash", `UPDATE coordination_import_records SET source_sha256='`+strings.Repeat("b", 64)+`'`)
	refused("jobs/blob-source", `UPDATE coordination_import_records SET source=CAST(source AS BLOB)`)
	refused("jobs/rehashed-item", rehash("coordination_import_records", "item_json", "item_sha256", `1=1`, `Original done`, `Changed done`))
	refused("jobs/original-history", `UPDATE job_history SET state_json=json_set(state_json,'$.brief','Changed original') WHERE revision=1 AND job_id=(SELECT job_id FROM coordination_import_records)`)
	refused("jobs/checkpoint", `UPDATE job_checkpoints SET done='Changed checkpoint' WHERE job_id=(SELECT job_id FROM coordination_import_records)`)
	refused("jobs/revision", `UPDATE coordination_import_state SET revision=2`)
	refused("messages/missing", `DELETE FROM coordination_import_messages WHERE source_key='root'`)
	refused("messages/blob-key", `UPDATE coordination_import_messages SET source_key=CAST(source_key AS BLOB) WHERE source_key='root'`)
	refused("messages/rehashed-body", rehash("coordination_import_messages", "item_json", "item_sha256", `source_key='root'`, `Historical`, `False`))
	refused("messages/stored-body", `UPDATE inbox_messages SET body='Changed' WHERE id=(SELECT message_id FROM coordination_import_messages WHERE source_key='root')`)
	root := `(SELECT message_id FROM coordination_import_messages WHERE source_key='root')`
	reply := `(SELECT message_id FROM coordination_import_messages WHERE source_key='historical-reply')`
	refused("messages/self-parent", `UPDATE inbox_messages SET reply_to_message_id=id WHERE id=`+root)
	refused("messages/cycle", `UPDATE inbox_messages SET reply_to_message_id=`+reply+` WHERE id=`+root)
	refused("messages/seen-lost", `UPDATE inbox_recipient_state SET seen=0,acknowledged=0 WHERE message_id=`+reply)
	refused("messages/acknowledged-lost", `UPDATE inbox_recipient_state SET acknowledged=0 WHERE message_id=`+reply)
	refused("messages/state-revision", `UPDATE inbox_recipient_state SET revision=2 WHERE message_id=`+reply)
	refused("messages/partial-index", `CREATE INDEX arbitrary_message_provenance ON coordination_import_messages(source) WHERE source<>''`)

	latest := `; UPDATE project_map_import_history SET record_json=(SELECT record_json FROM project_map_import_sources) WHERE revision=2`
	refused("map/mapping", `UPDATE project_map_import_sources SET record_json=json_set(record_json,'$.mappings[0].entry_revision',999)`+latest)
	refused("map/oversized", `UPDATE project_map_import_sources SET record_json=json_set(record_json,'$.document.entries[0].provenance.uncertainty',replace(hex(zeroblob(300000)),'0','x'))`+latest)
	refused("map/worker", `UPDATE project_map_import_history SET worker_id='different-worker' WHERE revision=1`)
	refused("map/missing-history", `DELETE FROM project_map_import_history WHERE revision=1`)
	refused("map/missing-approval", `DELETE FROM project_map_import_approval_history WHERE source_revision=1 AND item_key='track-b'`)
	refused("map/missing-source-proof", `DELETE FROM project_map_import_source_proofs WHERE revision=1`)
	refused("map/missing-initial-capture", `DELETE FROM project_map_import_initial_captures WHERE item_key='track-b'`)
	refused("map/missing-first-capture", `DELETE FROM project_map_import_first_captures WHERE item_key='track-a'`)
	refused("map/missing-latest-occurrence", `DELETE FROM project_map_import_latest_occurrences WHERE item_key='track-b'`)
	refused("map/item-key", `UPDATE project_map_import_items SET item_key='unknown-item' WHERE item_key='track-b'`)
	refused("map/schema", schema("project_map_import_sources", "ON DELETE CASCADE", "ON DELETE NO ACTION"))
}

// The oldest imported jobs were stored before job history held their progress.
func TestRemovedImportAcceptsJobHistoryWithoutProgress(t *testing.T) {
	bundle := restoreBundle(t, removedRecordsFixture(t))
	mutateBundleSQL(t, bundle.Path, `UPDATE job_history SET state_json=json_remove(state_json,'$.progress') WHERE revision=1 AND job_id=(SELECT job_id FROM coordination_import_records)`)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
}

func TestRemovedFeatureChecksReportCancellation(t *testing.T) {
	bundle := restoreBundle(t, removedRecordsFixture(t))
	for _, check := range []string{"historycollect", "coordimport"} {
		base, cancel := context.WithCancel(t.Context())
		ctx := &historyScanCancellation{Context: base, cancel: cancel, phase: "github.com/FireController-FireDevOps/FireController/internal/" + check + ".ValidateSnapshot"}
		_, err := Inspect(ctx, bundle.Path)
		cancel()
		if !ctx.fired.Load() {
			t.Fatal(check, "was not interrupted", err)
		}
		backupCode(t, err, "backup_unavailable")
	}
}
