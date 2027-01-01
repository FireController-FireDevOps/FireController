package backup

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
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

func TestProjectHandleBackupPreservesOpaqueIdentity(t *testing.T) {
	ctx := t.Context()
	f, db := currentReceiptSource(t)
	const projectID = "retained/project name"
	if core.ValidRetainedProjectID(projectID) {
		t.Fatal("fixture must differ from accepted browser session identifiers")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO projects VALUES(?,'Retained Opaque',992,'synthetic/opaque');
		INSERT INTO workers VALUES(?,'retained-worker','Retained Worker');
		INSERT INTO project_handles VALUES(?,'retained-opaque')`, projectID, projectID, projectID); err != nil {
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
		t.Fatal("current source could not be backed up", err)
	}
	predecessorBefore := restoreTree(t, predecessor.Path)
	inactive := filepath.Join(t.TempDir(), "restored")
	if restored, err := Restore(ctx, predecessor.Path, inactive); err != nil || restored.State != "inactive" {
		t.Fatal("source bundle could not be restored inactively", err)
	}
	copyDB, err := openSnapshot(ctx, filepath.Join(inactive, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	assertIdentity(copyDB)
	var handle string
	if err := copyDB.QueryRowContext(ctx, `SELECT handle FROM project_handles WHERE project_id=?`, projectID).Scan(&handle); err != nil || handle != "retained-opaque" {
		t.Fatalf("restore changed the retained handle: %q: %v", handle, err)
	}
	if !reflect.DeepEqual(predecessorBefore, restoreTree(t, predecessor.Path)) {
		t.Fatal("restore changed the immutable source bundle")
	}
}

func assertResealedSchemaRefused(t *testing.T, path string) {
	t.Helper()
	if _, err := inspectBundleIntegrity(t.Context(), path); err != nil {
		t.Fatalf("mutated bundle did not pass byte-integrity checks: %v", err)
	}
	assertSharedProjectBundleRefused(t, path)
}
