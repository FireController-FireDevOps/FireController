package backup

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/benhook1013/FireController/internal/reviews"
)

func TestCurrentReviewSchemaRestorableBackup(t *testing.T) {
	store, dir := historyInventoryFixture(t)
	historyInventorySeedPull(t, store)
	const logical = "SELECT project_id, number, version_revision, title, state, head_sha, base_ref, base_sha FROM review_pull_versions ORDER BY project_id,number,version_revision"
	beforeStartup := restoreRows(t, store.DB(), logical)
	if len(beforeStartup) == 0 {
		t.Fatal("fixture did not retain pull facts before startup")
	}
	if err := reviews.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if afterStartup := restoreRows(t, store.DB(), logical); !reflect.DeepEqual(beforeStartup, afterStartup) {
		t.Fatalf("startup changed retained pull facts: before %v, after %v", beforeStartup, afterStartup)
	}
	versions, err := validateSchema(t.Context(), store.DB(), false)
	if err != nil || versions["reviews"] != reviews.ReviewTopologySchemaVersion {
		t.Fatal("current schema failed independent inventory", versions, err)
	}
	original := backupRows(t, store.DB())
	bundle, err := Create(t.Context(), store, dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	immutable := restoreTree(t, bundle.Path)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	restored, err := Restore(t.Context(), bundle.Path, destination)
	if err != nil || restored.State != "inactive" {
		t.Fatal(restored, err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	retained := backupRows(t, db)
	for _, table := range []string{"review_snapshots", "review_workspace", "review_pull_versions", "review_pull_memberships", "review_current_pulls", "review_hosted_discovery_state"} {
		if retained[table] != original[table] {
			t.Fatal("restoration changed", table)
		}
	}
	if !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
		t.Fatal("inspection/restore changed bundle")
	}
}
