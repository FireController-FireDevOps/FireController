package backup

import (
	"database/sql"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/reviews"
)

func TestCurrentReviewSchemaRestorableBackup(t *testing.T) {
	fixture := historyInventoryAPIFixture(t)
	store, dir := fixture.store, fixture.dir
	var revision int64
	fixture.request(t, http.MethodPost, "/api/v1/projects/"+fixture.project+"/reviews/observations",
		reviews.ObservationRequest{
			ExpectedRevision: &revision,
			RepositoryID:     991,
			Source:           "schema-lineage",
			ObservedAt:       time.Now().UTC().Format(time.RFC3339Nano),
			Queue: []reviews.PullInput{{
				Number: 7, Title: "Retained merged PR", State: "merged", BaseRef: "main",
				HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40),
				CIState: "success", Mergeability: "mergeable", Complete: true,
			}},
		})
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
	if err != nil || versions["reviews"] != reviews.ReviewRetirementOwnershipSchemaVersion {
		t.Fatal("current schema failed independent inventory", versions, err)
	}
	assertCurrentHistoryViewLayouts(t, store.DB())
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
	for _, table := range []string{"review_snapshots", "review_workspace", "review_pull_versions", "review_pull_memberships", "review_current_pulls", "review_hosted_discovery_state", "review_queue_versions", "review_queue_snapshots"} {
		if retained[table] != original[table] {
			t.Fatal("restoration changed", table)
		}
	}
	if !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
		t.Fatal("inspection/restore changed bundle")
	}
}

func assertCurrentHistoryViewLayouts(t *testing.T, db *sql.DB) {
	t.Helper()
	// Current uses the derived-selection v17 views, not the stored variant.
	if err := validateHistoryViewsForLayout(t.Context(), db, reviews.ReviewTopologySchemaVersion, false); err != nil {
		t.Fatalf("derived-selection v17 rejected the current views: %v", err)
	}
	backupCode(t, validateHistoryViewsForLayout(t.Context(), db, reviews.ReviewTopologySchemaVersion, true), "backup_invalid")
}

func TestCurrentHistoryViewCatalogLayouts(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range reviews.HistoryReadViewSQL() {
		if _, err := db.ExecContext(t.Context(), ddl); err != nil {
			t.Fatal(err)
		}
	}
	assertCurrentHistoryViewLayouts(t, db)
}
