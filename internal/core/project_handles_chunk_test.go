package core

import (
	"path/filepath"
	"testing"
	"time"
)

func TestProjectHandleStartupValidatesUnstampedPublicationAliases(t *testing.T) {
	for _, tc := range []struct {
		name, slug           string
		sameOwner, uppercase bool
	}{
		{name: "current ID conflict", slug: "shared"},
		{name: "current handle conflict", slug: "one"},
		{name: "current same owner handle", slug: "one", sameOwner: true},
		{name: "current same owner ID", slug: "shared", sameOwner: true},
		{name: "uppercase current same owner handle", slug: "one", sameOwner: true, uppercase: true},
		{name: "uppercase current publication alias", slug: "publication-one", sameOwner: true, uppercase: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := filepath.Join(t.TempDir(), "private")
			store, err := Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			if _, err = store.DB().ExecContext(ctx, `INSERT INTO projects VALUES
				('shared','One',1,'owner/one'),('project-two','Two',2,'owner/two');
				INSERT INTO project_handles VALUES('shared','one'),('project-two','two');
				CREATE TABLE project_publications(project_id TEXT PRIMARY KEY REFERENCES projects(id),slug TEXT NOT NULL UNIQUE,enabled INTEGER NOT NULL CHECK(enabled IN (0,1)))`); err != nil {
				t.Fatal(err)
			}
			if tc.uppercase {
				if _, err = store.DB().ExecContext(ctx, `ALTER TABLE project_publications RENAME TO retained_publications;
				 ALTER TABLE retained_publications RENAME TO "PROJECT_PUBLICATIONS"`); err != nil {
					t.Fatal(err)
				}
			}
			owner := "project-two"
			if tc.sameOwner {
				owner = "shared"
			}
			if _, err = store.DB().ExecContext(ctx, `INSERT INTO project_publications VALUES(?,?,1)`, owner, tc.slug); err != nil {
				t.Fatal(err)
			}

			if err = store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(ctx, dir)
			if reopened != nil {
				defer reopened.Close()
			}
			if tc.sameOwner {
				if err != nil {
					t.Fatal(err)
				}
				if got, err := reopened.ResolveProjectID(ctx, tc.slug); err != nil || got != owner {
					t.Fatalf("same-owner alias resolved to %q: %v", got, err)
				}
				var storedOwner, storedSlug string
				var enabled int
				err := reopened.DB().QueryRowContext(ctx, `SELECT project_id,slug,enabled FROM project_publications WHERE project_id=?`, owner).Scan(&storedOwner, &storedSlug, &enabled)
				if err != nil || storedOwner != owner || storedSlug != tc.slug || enabled != 1 {
					t.Fatalf("current same-owner publication changed: %q/%q/%d, %v", storedOwner, storedSlug, enabled, err)
				}
				return
			}
			browserCoreCode(t, err, "schema_invalid")
		})
	}
}

func TestProjectHandleStartupKeepsLargeOpaqueIdentityInSQLite(t *testing.T) {
	const prefixLength = 8 * 1024 * 1024
	const suffix = "\u96ea\U0001f525 Branch"
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB().ExecContext(ctx, `INSERT INTO projects(id,name,github_repository_id,repository)
 VALUES(printf('%.*c',?,'q')||?,'Wide',1,'owner/wide');
 INSERT INTO project_handles SELECT id,'wide' FROM projects`, prefixLength, suffix); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir, WithSchemaMigrationTimeout(8*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var matchingBytes bool
	var storedSize int
	if err := reopened.DB().QueryRowContext(ctx, `SELECT CAST(h.project_id AS BLOB)=CAST(printf('%.*c',?,'q')||? AS BLOB),
	length(CAST(h.project_id AS BLOB)) FROM project_handles h JOIN projects p ON h.project_id=p.id
	WHERE h.handle='wide'`, prefixLength, suffix).Scan(&matchingBytes, &storedSize); err != nil || !matchingBytes || storedSize != prefixLength+len(suffix) {
		t.Fatalf("large opaque ID was not preserved: same bytes=%t size=%d err=%v", matchingBytes, storedSize, err)
	}
}
