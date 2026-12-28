package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	sqlite3 "modernc.org/sqlite/lib"
)

// Seed archived records directly. No retired collection engine is available
// to the production backup package or to this fixture.
func historyCollectionRestoreFixture(t *testing.T) (*restoreFixture, string, string) {
	t.Helper()
	f := removedRecordsFixture(t)
	var captured, pending string
	if err := f.store.DB().QueryRow("SELECT id FROM history_collections WHERE state='paused' AND reason='rate_limited' AND page_count=2 AND record_count=2 AND pass_number=2 AND position_json='{\"pull_index\":0,\"resource\":\"reviews\",\"page\":2}'").Scan(&captured); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRow("SELECT id FROM history_collections WHERE state='queued' AND page_count=0 AND revision=1").Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSchema(t.Context(), f.store.DB(), false); err != nil {
		t.Fatal("canonical collection physical schema refused", err)
	}
	tx, err := f.store.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = historycollect.ValidateSnapshot(t.Context(), tx); err != nil {
		t.Fatal("canonical retained records failed owning logical validation", err)
	}
	return f, captured, pending
}

func historyCollectionQueries() map[string]string {
	return map[string]string{
		"operations":        `SELECT * FROM history_collections ORDER BY id`,
		"immutable-pages":   `SELECT * FROM history_collection_pages ORDER BY collection_id,sequence`,
		"source-identities": `SELECT * FROM history_collection_seen ORDER BY collection_id,pass_number,record_id`,
		"receipts":          `SELECT * FROM receipts ORDER BY instance_id,principal_id,project_id,operation,target,key`,
		"events":            `SELECT * FROM events ORDER BY sequence`,
		"jobs":              `SELECT * FROM jobs ORDER BY project_id,id`,
		"messages":          `SELECT * FROM inbox_messages ORDER BY sequence`,
		"native-journal":    `SELECT * FROM review_operations ORDER BY id`,
		"native-evidence":   `SELECT * FROM review_execution_evidence ORDER BY id`,
	}
}
func TestHistoryCollectionBundlePreservesCapturedPagesAndPendingCheckpoint(t *testing.T) {
	f, _, _ := historyCollectionRestoreFixture(t)
	if _, err := f.store.DB().Exec(`CREATE INDEX history_collection_resource_lookup ON history_collection_pages(project_id,resource)`); err != nil {
		t.Fatal(err)
	}
	queries := historyCollectionQueries()
	before := map[string][][]any{}
	for name, q := range queries {
		before[name] = restoreRows(t, f.store.DB(), q)
	}
	bundle := restoreBundle(t, f)
	tree := restoreTree(t, bundle.Path)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tree, restoreTree(t, bundle.Path)) {
		t.Fatal("inspection modified immutable collection bundle")
	}
	target := filepath.Join(t.TempDir(), "restored-collection")
	restored, err := Restore(t.Context(), bundle.Path, target)
	if err != nil {
		t.Fatal(err)
	}
	if restored.State != "inactive" || restored.InstanceID == f.store.InstanceID() {
		t.Fatal("collection restore activated or reused old identity")
	}
	db, err := openSnapshot(t.Context(), filepath.Join(target, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, q := range queries {
		if !reflect.DeepEqual(before[name], restoreRows(t, db, q)) {
			t.Fatalf("restore changed retained %s", name)
		}
		if !reflect.DeepEqual(before[name], restoreRows(t, f.store.DB(), q)) {
			t.Fatalf("backup changed live %s", name)
		}
	}
	var state, version string
	var activeOriginal int
	if err = db.QueryRow(`SELECT value FROM metadata WHERE key='restore:state'`).Scan(&state); err != nil || state != "inactive" {
		t.Fatal("restore was not held inactive")
	}
	if err = db.QueryRow(`SELECT value FROM metadata WHERE key='schema:history_collection'`).Scan(&version); err != nil || version != "1" {
		t.Fatal("collection schema version not retained")
	}
	if err = db.QueryRow(`SELECT count(*) FROM credentials WHERE is_admin=1 AND revoked=0 AND token_sha256 IN (SELECT token_sha256 FROM credentials WHERE principal_id=?)`, f.principal).Scan(&activeOriginal); err != nil || activeOriginal != 0 {
		t.Fatal("restore resurrected original collection credential")
	}
}

func TestHistoryCollectionBundleRejectsResealedCorruptionBeforeDestinationWrites(t *testing.T) {
	f, captured, _ := historyCollectionRestoreFixture(t)
	copyBundle := historyInventoryBundleCopies(restoreBundle(t, f))
	cases := map[string]string{
		"cross-project-page": `UPDATE history_collection_pages SET project_id='another-project' WHERE sequence=1`,
		"missing-page":       `DELETE FROM history_collection_seen WHERE page_id IN (SELECT id FROM history_collection_pages WHERE sequence=1); DELETE FROM history_collection_pages WHERE sequence=1`,
		"seen-mismatch":      `UPDATE history_collection_seen SET record_id='999' WHERE record_id='201'`,
		"checkpoint":         `UPDATE history_collections SET position_json=json_set(position_json,'$.page',3) WHERE id=?`,
		"page-count":         `UPDATE history_collections SET page_count=page_count+1 WHERE id=?`,
		"record-count":       `UPDATE history_collections SET record_count=record_count+1 WHERE id=?`,
		"body-hash":          `UPDATE history_collection_pages SET body_sha256='` + strings.Repeat("0", 64) + `' WHERE sequence=2`,
		"pending-index":      `DROP INDEX history_collection_pending`,
		"nullable-body":      `PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=replace(sql,'body_json TEXT NOT NULL','body_json TEXT') WHERE name='history_collection_pages'; PRAGMA writable_schema=OFF`,
		"seen-key":           `PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=replace(sql,'PRIMARY KEY(collection_id,pass_number,record_id)','PRIMARY KEY(collection_id,record_id,pass_number)') WHERE name='history_collection_seen'; PRAGMA writable_schema=OFF`,
	}
	for name, query := range cases {
		t.Run(name, func(t *testing.T) {
			bundle := copyBundle(t)
			if strings.Contains(query, "?") {
				mutateBundleSQL(t, bundle.Path, query, captured)
			} else {
				mutateBundleSQL(t, bundle.Path, query)
			}
			historyCollectionRefuseBundle(t, bundle.Path)
		})
	}
	t.Run("rehash-wrong-body-scope", func(t *testing.T) {
		bundle := copyBundle(t)
		db, err := sql.Open("sqlite", filepath.Join(bundle.Path, "firecontroller.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		var id, body string
		if err = db.QueryRow(`SELECT id,body_json FROM history_collection_pages WHERE sequence=2`).Scan(&id, &body); err != nil {
			db.Close()
			t.Fatal(err)
		}
		var capture historycollect.Capture
		if err = json.Unmarshal([]byte(body), &capture); err != nil {
			db.Close()
			t.Fatal(err)
		}
		capture.RepositoryID++
		b, err := json.Marshal(capture)
		if err != nil {
			db.Close()
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if _, err = db.Exec(`UPDATE history_collection_pages SET body_json=?,body_sha256=? WHERE id=?`, string(b), hex.EncodeToString(sum[:]), id); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		resealBundle(t, bundle.Path, nil)
		historyCollectionRefuseBundle(t, bundle.Path)
	})
}
func historyCollectionRefuseBundle(t *testing.T, path string) {
	t.Helper()
	_, err := Inspect(t.Context(), path)
	backupCode(t, err, "backup_invalid")
	target := filepath.Join(t.TempDir(), "must-not-exist")
	_, err = Restore(t.Context(), path, target)
	backupCode(t, err, "backup_invalid")
	if _, err = os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("malformed collection wrote restore destination")
	}
}

func TestHistoryCollectionBundleCancellationIsUnavailable(t *testing.T) {
	f, _, _ := historyCollectionRestoreFixture(t)
	bundle := restoreBundle(t, f)
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &historyScanCancellation{Context: base, cancel: cancel, phase: "github.com/FireController-FireDevOps/FireController/internal/historycollect.ValidateSnapshot"}
	_, err := Inspect(ctx, bundle.Path)
	if !ctx.fired.Load() {
		t.Fatal("collection validator was not interrupted", err)
	}
	backupCode(t, err, "backup_unavailable")
}

func TestHistoryCollectionInventoryDistinguishesFailedReadFromCorruption(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := t.Context()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := historycollect.ValidateSnapshot(ctx, tx); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("snapshot read lost the operational failure: %v", err)
	} else {
		backupCode(t, historyCollectionInventoryError(ctx, err), "backup_unavailable")
	}

	readFailure := fmt.Errorf("snapshot read: %w", coordinationReadFailure(sqlite3.SQLITE_IOERR_READ))
	backupCode(t, historyCollectionInventoryError(ctx, readFailure), "backup_unavailable")
	for _, table := range []string{"history_collections", "history_collection_pages", "history_collection_seen"} {
		backupCode(t, tableInventoryReadError(ctx, table, readFailure), "backup_unavailable")
	}
	backupCode(t, historyCollectionInventoryError(ctx, coordinationReadFailure(sqlite3.SQLITE_CORRUPT)), "backup_invalid")
}
