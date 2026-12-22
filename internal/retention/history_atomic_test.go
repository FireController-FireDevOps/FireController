package retention

import (
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// A superseded run version and its findings leave together or not at all: when
// one finding is still referenced, when a pass is interrupted, and across
// batches. Each run has 100 findings, the most a review can hold.
func TestRunVersionAndFindingsArePrunedTogether(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = reviews.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old, fresh := now.Add(-31*24*time.Hour).UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano)
	s1, s2, s3 := core.NewID("review_snapshot"), core.NewID("review_snapshot"), core.NewID("review_snapshot")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB().Exec(q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Fixture',1,'test/retention')`)
	exec(`INSERT INTO review_snapshots VALUES('p',?,1,1,'fixture',?,?,printf('%064d',1)),('p',?,2,1,'fixture',?,?,printf('%064d',2)),('p',?,3,1,'fixture',?,?,printf('%064d',3))`, s1, old, old, s2, old, old, s3, fresh, fresh)
	exec(`INSERT INTO review_workspace VALUES('p',3,?)`, s3)
	// Runs r1 to r8 each have superseded version 1 and current version 2.
	const runs = `WITH RECURSIVE r(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM r WHERE n<8),f(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM f WHERE x<100),v(rev) AS (VALUES(1),(2)) `
	exec(runs + `INSERT INTO review_run_versions(project_id,id,version_revision,pull_number,source,source_run_id,channel,head_sha,reviewer,scope,outcome,attributable,complete,started_at,finished_at,found,accepted,routed,finalized,fixed,coverage_limits_json)
SELECT 'p','r'||n,rev,1,'fixture','r'||n,'cli',printf('%040d',1),'','','completed',1,1,'','',100,0,0,0,0,'[]' FROM r,v`)
	exec(runs + `INSERT INTO review_run_memberships(project_id,id,start_revision,end_revision,version_revision,pull_number,run_order)
SELECT 'p','r'||n,rev,CASE rev WHEN 1 THEN 2 END,rev,1,n FROM r,v`)
	exec(runs + `INSERT INTO review_finding_texts SELECT 'p','r'||n,'f'||x,1,'Title','Detail','low' FROM r,f`)
	exec(runs + `INSERT INTO review_finding_versions(project_id,run_id,run_version_revision,pull_number,position,source_finding_id,text_revision,disposition,decision_reason,actor,decided_at,fix_sha,proof_note,resolved_at)
SELECT 'p','r'||n,rev,1,x,'f'||x,1,'pending','','','','','','' FROM r,v,f`)
	exec(`CREATE TABLE test_finding_reference(project_id TEXT,run_id TEXT,version INT,finding TEXT,FOREIGN KEY(project_id,run_id,version,finding) REFERENCES review_finding_versions)`)
	exec(`INSERT INTO test_finding_reference VALUES('p','r3',1,'f50')`)

	// kept lists the runs whose superseded version remains, and fails when any
	// version has lost only some of its findings.
	kept := func() map[string]bool {
		t.Helper()
		out := map[string]bool{}
		rows, err := store.DB().Query(`SELECT v.id,v.version_revision,(SELECT count(*) FROM review_finding_versions f WHERE f.project_id=v.project_id AND f.run_id=v.id AND f.run_version_revision=v.version_revision) FROM review_run_versions v`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		current := 0
		for rows.Next() {
			var id string
			var revision, findings int
			if err = rows.Scan(&id, &revision, &findings); err != nil {
				t.Fatal(err)
			}
			if findings != 100 {
				t.Errorf("%s version %d kept %d of 100 findings", id, revision, findings)
			}
			if revision == 1 {
				out[id] = true
			} else {
				current++
			}
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		if current != 8 {
			t.Errorf("%d of 8 current versions remain", current)
		}
		return out
	}
	prune := func(dryRun bool) (map[string]int64, error) {
		p := &pass{store: store, dryRun: dryRun, deleted: map[string]int64{}}
		err := pruneReviewHistory(t.Context(), p, now.Add(-DefaultHistory))
		return p.deleted, err
	}
	expect := func(step string, got map[string]int64, versions int64) {
		t.Helper()
		if got["review_run_versions"] != versions || got["review_finding_versions"] != 100*versions {
			t.Errorf("%s: %d run versions and %d findings, want %d and %d", step, got["review_run_versions"], got["review_finding_versions"], versions, 100*versions)
		}
	}

	dry, err := prune(true)
	if err != nil {
		t.Fatal(err)
	}
	expect("dry run", dry, 7)

	// Four runs with their findings fill one batch, so r1, r2, r4 and r5 are
	// committed before the second batch stops at r7 and rolls back whole.
	exec(`CREATE TRIGGER test_interrupt BEFORE DELETE ON review_run_versions WHEN OLD.id='r7' BEGIN SELECT RAISE(ABORT,'synthetic interruption'); END`)
	first, err := prune(false)
	if err == nil {
		t.Fatal("the pass was not interrupted")
	}
	expect("interrupted pass", first, 4)
	if got := kept(); !maps.Equal(got, map[string]bool{"r3": true, "r6": true, "r7": true, "r8": true}) {
		t.Errorf("interrupted pass kept %v", got)
	}

	exec(`DROP TRIGGER test_interrupt`)
	second, err := prune(false)
	if err != nil {
		t.Fatal(err)
	}
	expect("resumed pass", second, 3)
	if got := kept(); !maps.Equal(got, map[string]bool{"r3": true}) {
		t.Errorf("resumed pass kept %v", got)
	}

	exec(`DELETE FROM test_finding_reference`)
	last, err := prune(false)
	if err != nil {
		t.Fatal(err)
	}
	expect("unreferenced pass", last, 1)
	if got := kept(); len(got) != 0 {
		t.Errorf("unreferenced pass kept %v", got)
	}
}
