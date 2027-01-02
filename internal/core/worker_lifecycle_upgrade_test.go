package core

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestWorkerLifecycleAdditiveUpgradeAndPredecessorCopy(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	oldDir := t.TempDir()
	oldPath := filepath.Join(oldDir, "firecontroller.sqlite")
	// Model the exact predecessor layout and take a clean copy before opening
	// it with the new schema. A retained worker has no inferred type.
	for _, statement := range []string{
		`DROP TRIGGER worker_lifecycle_job_update`,
		`DROP TRIGGER worker_lifecycle_job_delete`,
		`DROP TRIGGER worker_lifecycle_wake_claim`,
		`DROP TABLE worker_lifecycles`,
		`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('project_fixture','Fixture',1,'owner/fixture')`,
		`INSERT INTO workers(project_id,id,name) VALUES('project_fixture','worker_fixture','Existing worker')`,
	} {
		if _, err := store.DB().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.DB().ExecContext(ctx, `VACUUM INTO ?`, oldPath); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	ok, err := MatchesBaselineSchema(ctx, upgraded.DB())
	if err != nil || !ok {
		t.Fatal("upgraded schema does not match a fresh setup", ok, err)
	}
	var versions, types int
	if err := upgraded.DB().QueryRowContext(ctx, `PRAGMA user_version`).Scan(&versions); err != nil || versions != SchemaVersion {
		t.Fatal("baseline version changed", versions, err)
	}
	if err := upgraded.DB().QueryRowContext(ctx, `SELECT count(*) FROM worker_lifecycles`).Scan(&types); err != nil || types != 0 {
		t.Fatal("upgrade assigned existing workers a type", types, err)
	}
	old, err := sql.Open("sqlite", oldPath)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	var worker string
	var migrated bool
	if err := old.QueryRow(`SELECT name,EXISTS(SELECT 1 FROM sqlite_schema WHERE name='worker_lifecycles') FROM workers WHERE id='worker_fixture'`).Scan(&worker, &migrated); err != nil || migrated || worker != "Existing worker" {
		t.Fatal("predecessor snapshot lost its original schema or data", worker, migrated, err)
	}
	if ok, err := MatchesBaselineSchema(ctx, old); err != nil || !ok {
		t.Fatal("predecessor snapshot no longer accepted by the new validator", ok, err)
	}
}
