package backup

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestNamedCIWatchSchemaCompatibility(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	bundle := restoreBundle(t, f)
	check := func(variant string, wantObjects int) {
		t.Helper()
		if _, err := Inspect(ctx, bundle.Path); err != nil {
			t.Fatalf("%s inspect: %v", variant, err)
		}
		destination := filepath.Join(t.TempDir(), variant)
		restored, err := Restore(ctx, bundle.Path, destination)
		if err != nil || restored.State != "inactive" || restored.SourceInstanceID != f.store.InstanceID() || restored.InstanceID == restored.SourceInstanceID {
			t.Fatalf("%s restore: %+v %v", variant, restored, err)
		}
		db, err := openSnapshot(ctx, filepath.Join(destination, "firecontroller.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		const countSQL = "SELECT count(*) FROM sqlite_schema WHERE name IN ('named_ci_watches','sqlite_autoindex_named_ci_watches_1','named_ci_watch_pending')"
		var n int
		err = db.QueryRowContext(ctx, countSQL).Scan(&n)
		_ = db.Close()
		if err != nil || n != wantObjects {
			t.Fatalf("%s before startup: objects=%d err=%v", variant, n, err)
		}
		s, err := core.Open(ctx, destination)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err = s.DB().QueryRowContext(ctx, countSQL).Scan(&n); err != nil || n != 3 {
			t.Fatalf("%s after startup: objects=%d err=%v", variant, n, err)
		}
	}
	check("current", 3)
	mutateBundleSQL(t, bundle.Path, "DROP TABLE named_ci_watches")
	check("pre-watch", 0)
	mutateBundleSQL(t, bundle.Path, "CREATE TABLE unrelated(a TEXT)")
	assertCurrentSummaryInventoryRefused(t, bundle, false)
	mutateBundleSQL(t, bundle.Path, "DROP TABLE unrelated")
	mutateBundleSQL(t, bundle.Path, "CREATE TABLE named_ci_watches(id TEXT)")
	assertCurrentSummaryInventoryRefused(t, bundle, false)
	mutateBundleSQL(t, bundle.Path, "DROP TABLE named_ci_watches")
	mutateBundleSQL(t, bundle.Path, "CREATE TABLE named_ci_watches(id TEXT PRIMARY KEY)")
	assertCurrentSummaryInventoryRefused(t, bundle, false)
}
