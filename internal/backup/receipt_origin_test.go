package backup

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/core"
)

func currentReceiptSource(t *testing.T) (*restoreFixture, *sql.DB) {
	t.Helper()
	f := newRestoreFixture(t)
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.Abs(filepath.Join(f.dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=rw"}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return f, db
}

func TestCurrentReceiptOriginsSurviveBackupAndRestore(t *testing.T) {
	f, db := currentReceiptSource(t)
	response := " {\n \"retained\":\"<origin> & 雪\"\n } "
	if _, err := db.Exec(`INSERT INTO receipts SELECT ?,principal_id,project_id,operation,target,key,fingerprint,?,created_at FROM receipts LIMIT 1`, core.NewID("instance"), response); err != nil {
		t.Fatal(err)
	}
	const receipts = `SELECT * FROM receipts ORDER BY instance_id,principal_id,project_id,operation,target,key`
	before := restoreRows(t, db, receipts)
	var origins int
	if err := db.QueryRow(`SELECT count(DISTINCT instance_id) FROM receipts`).Scan(&origins); err != nil || origins != 2 {
		t.Fatal("expected two distinct receipt origins", origins, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	bundle, err := CreateFromDirectory(t.Context(), f.dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	if _, err := Restore(t.Context(), bundle.Path, destination); err != nil {
		t.Fatal(err)
	}
	restored, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if got := restoreRows(t, restored, receipts); !reflect.DeepEqual(got, before) {
		t.Fatal("restore changed retained receipt identities or bytes")
	}
}

func TestProjectHandleBackupPreservesOpaquePredecessorIdentity(t *testing.T) {
	ctx := t.Context()
	f, db := currentReceiptSource(t)
	const projectID = "retained/project name"
	if core.ValidRetainedProjectID(projectID) {
		t.Fatal("fixture must differ from accepted browser session identifiers")
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE project_handles;
		DELETE FROM metadata WHERE key='schema:project_handles';
		INSERT INTO projects VALUES(?,'Retained Opaque',992,'synthetic/opaque');
		INSERT INTO workers VALUES(?,'retained-worker','Retained Worker')`, projectID, projectID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	assertIdentity := func(db *sql.DB) {
		t.Helper()
		var owner, workerProject string
		if err := db.QueryRowContext(ctx, `SELECT p.id,w.project_id FROM projects p
			JOIN workers w ON w.project_id=p.id WHERE w.id='retained-worker'`).Scan(&owner, &workerProject); err != nil ||
			owner != projectID || workerProject != projectID {
			t.Fatalf("retained project identity or worker ownership changed: %q %q %v", owner, workerProject, err)
		}
	}
	destination := filepath.Join(t.TempDir(), "bundles")
	predecessor, err := CreateFromDirectory(ctx, f.dir, destination)
	if err != nil {
		t.Fatal("compatible predecessor source could not be backed up", err)
	}
	predecessorBefore := restoreTree(t, predecessor.Path)
	inactive := filepath.Join(t.TempDir(), "restored-current-base")
	if restored, err := Restore(ctx, predecessor.Path, inactive); err != nil || restored.State != "inactive" {
		t.Fatal("predecessor bundle could not be restored inactively", err)
	}
	copyDB, err := openSnapshot(ctx, filepath.Join(inactive, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	assertIdentity(copyDB)
	var version, handleObjects int
	if err = copyDB.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != core.BaseSchemaVersion {
		t.Fatalf("restore relabeled the predecessor schema: %d %v", version, err)
	}
	if err = copyDB.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name='project_handles'`).Scan(&handleObjects); err != nil || handleObjects != 0 {
		t.Fatalf("restore silently assigned project handles: %d %v", handleObjects, err)
	}
	if !reflect.DeepEqual(predecessorBefore, restoreTree(t, predecessor.Path)) {
		t.Fatal("restore changed the immutable predecessor bundle")
	}

	upgraded, err := core.Open(ctx, f.dir)
	if err != nil {
		t.Fatal("compatible predecessor did not backfill handles", err)
	}
	defer upgraded.Close()
	assertIdentity(upgraded.DB())
	if handle, err := upgraded.ProjectHandle(ctx, projectID); err != nil || handle != "retained-opaque" {
		t.Fatalf("retained project did not receive its stable canonical handle: %q %v", handle, err)
	}
	current, err := Create(ctx, upgraded, f.dir, destination)
	if err != nil {
		t.Fatal("backup rejected opaque retained identity after backfill", err)
	}
	inactive = filepath.Join(t.TempDir(), "restored-current")
	if restored, err := Restore(ctx, current.Path, inactive); err != nil || restored.State != "inactive" {
		t.Fatal("current bundle could not be restored inactively", err)
	}
	currentDB, err := openSnapshot(ctx, filepath.Join(inactive, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer currentDB.Close()
	assertIdentity(currentDB)
	var handle string
	if err = currentDB.QueryRowContext(ctx, `SELECT handle FROM project_handles WHERE project_id=?`, projectID).Scan(&handle); err != nil || handle != "retained-opaque" {
		t.Fatalf("current restore changed the exact identity handle: %q %v", handle, err)
	}
}

func TestReceiptOriginInventoryAllowsEquivalentIdentifierCase(t *testing.T) {
	ctx := t.Context()
	f, db := currentReceiptSource(t)
	var ddl string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='receipts'`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	ddl = strings.ReplaceAll(ddl, "receipts", "RECEIPTS")
	ddl = strings.ReplaceAll(ddl, "key TEXT NOT NULL", "key TEXT /* retained lookup */ NOT NULL COLLATE BINARY")
	if _, err := db.Exec(`ALTER TABLE receipts RENAME TO previous_receipts; ` + ddl + `;
		INSERT INTO receipts SELECT * FROM previous_receipts; DROP TABLE previous_receipts;
		ALTER TABLE receipts RENAME COLUMN key TO "KEY"`); err != nil {
		t.Fatal(err)
	}
	before := restoreRows(t, db, `SELECT instance_id, principal_id, project_id, operation, target, key, fingerprint, response_json FROM receipts ORDER BY rowid`)
	if len(before) < 2 {
		t.Fatal("fixture lacks genuine mutation receipts")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(t.TempDir(), "bundles")
	checkBundle := func(source string) {
		t.Helper()
		bundle, err := CreateFromDirectory(ctx, source, backupDir)
		if err != nil {
			t.Fatal("inventory refused the startup-compatible receipt identifiers", err)
		}
		if _, err := Inspect(ctx, bundle.Path); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), "inactive")
		if _, err := Restore(ctx, bundle.Path, dest); err != nil {
			t.Fatal(err)
		}
		retained, err := openSnapshot(ctx, filepath.Join(dest, "firecontroller.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer retained.Close()
		var receiptDefinition string
		if err := retained.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='receipts' COLLATE NOCASE`).Scan(&receiptDefinition); err != nil || !strings.Contains(receiptDefinition, "/* retained lookup */ NOT NULL COLLATE BINARY") {
			t.Fatalf("backup lost the explicit default receipt collation: %v", err)
		}
		var name string
		if err := retained.QueryRow(`SELECT name FROM pragma_table_xinfo('receipts') WHERE lower(name)='key'`).Scan(&name); err != nil || name != "KEY" {
			t.Fatalf("backup rewrote retained identifier: %q %v", name, err)
		}
		after := restoreRows(t, retained, `SELECT instance_id, principal_id, project_id, operation, target, key, fingerprint, response_json FROM receipts ORDER BY rowid`)
		if !reflect.DeepEqual(before, after) {
			t.Fatal("restore changed retained receipt identity or bytes")
		}
	}

	checkBundle(f.dir)
	started, err := core.Open(ctx, f.dir)
	if err != nil {
		t.Fatal("startup refused the equivalent current identifier", err)
	}
	if err := started.Close(); err != nil {
		t.Fatal(err)
	}
	checkBundle(f.dir)
}

func TestProjectHandleBackupRejectsUnstampedNameConflict(t *testing.T) {
	ctx := t.Context()
	_, db := currentReceiptSource(t)
	if _, err := db.ExecContext(ctx, `DROP TABLE project_handles;
		DELETE FROM metadata WHERE key='schema:project_handles';`); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSchema(ctx, db, false); err != nil {
		t.Fatal("compatible unstamped layout was rejected", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX Project_Handles ON projects(name)`); err != nil {
		t.Fatal(err)
	}
	_, err := validateSchema(ctx, db, false)
	backupCode(t, err, "backup_invalid")
}

func assertResealedSchemaRefused(t *testing.T, path string) {
	t.Helper()
	if _, err := inspectBundleIntegrity(t.Context(), path); err != nil {
		t.Fatalf("mutated bundle did not pass byte-integrity checks: %v", err)
	}
	assertSharedProjectBundleRefused(t, path)
}
