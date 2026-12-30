package backup

import (
	"database/sql"
	"testing"
)

func TestManagedUnusableReceiptReadSelectsExactManifest(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	const fixture = `
CREATE TABLE managed_backup_bundles(id TEXT PRIMARY KEY, destination TEXT, source_instance_id TEXT, manifest_sha256 TEXT, state TEXT);
CREATE TABLE managed_backup_unusable(bundle_id TEXT PRIMARY KEY, destination TEXT, source_instance_id TEXT, manifest_sha256 TEXT);
INSERT INTO managed_backup_bundles VALUES
 ('current','local','instance','manifest-current','retained'),
 ('versioned','local','instance','manifest-new','retained'),
 ('other','other','instance','manifest-other','retained');
INSERT INTO managed_backup_unusable VALUES
 ('current','local','instance','manifest-current'),
 ('versioned','local','instance','manifest-old'),
 ('other','other','instance','manifest-other');`
	if _, err := db.ExecContext(ctx, fixture); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, managedUnusableReceiptIDsSQL, "local", "instance")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("missing exact manifest receipt: %v", rows.Err())
	}
	var id string
	if err := rows.Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != "current" || rows.Next() || rows.Err() != nil {
		t.Fatalf("unexpected selected receipt: id=%q err=%v", id, rows.Err())
	}
}
