package retention

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestQueueMembershipPruningPreservesProjectLocalConfigurationHistory(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := reviews.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	put(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES ('p','Fixture P',1,'fixture/p'),('q','Fixture Q',2,'fixture/q')`)
	put(`DROP TABLE IF EXISTS review_execution_config; CREATE TABLE review_execution_config(project_id TEXT, revision INTEGER, body_json TEXT, PRIMARY KEY(project_id,revision))`)
	keep, err := reviews.RetainQueueMembership(ctx, store.DB(), "p", []int64{1})
	if err != nil {
		t.Fatal(err)
	}
	drop, err := reviews.RetainQueueMembership(ctx, store.DB(), "p", []int64{2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reviews.RetainQueueMembership(ctx, store.DB(), "q", []int64{2}); err != nil {
		t.Fatal(err)
	}
	put(`INSERT INTO review_execution_config VALUES
	 ('p',1,json_object('queue',?)), ('p',2,'{"queue":[2]}'), ('p',3,'{}'), ('q',1,json_object('queue',?))`, keep, drop)
	p := pass{store: store, deleted: map[string]int64{}}
	if err := pruneQueueMembershipVersions(ctx, &p, historyReferences{}, "p", ""); err != nil {
		t.Fatal(err)
	}
	check := func(project, version string, want bool) {
		t.Helper()
		var present bool
		if err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_queue_versions WHERE project_id=? AND id=?)`, project, version).Scan(&present); err != nil || present != want {
			t.Fatalf("version receipt for %s: got %v want %v: %v", project, present, want, err)
		}
	}
	check("p", keep, true)
	check("p", drop, false)
	check("q", drop, true)
}
