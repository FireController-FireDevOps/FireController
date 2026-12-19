package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestLifecycleTracksUnqueuedJobBlockerOnCurrentComparison(t *testing.T) {
	f, s, _ := lifecycleFixture(t)
	const number = 79
	blocking := lifecyclePull(number)
	blocking.HeadSHA = strings.Repeat("c", 40)
	reader := &ciWatchReader{
		pulls:  map[int64]reviewprovider.Pull{2: lifecyclePull(2), number: blocking},
		states: map[int64]string{number: "satisfied"},
	}
	readers := map[string]TargetReader{"test-capability": reader}
	const jobID = "job-uncertain-typed"
	if _, err := f.store.DB().Exec(`INSERT INTO jobs(project_id,id,title,brief,status,revision,created_at,updated_at)
		VALUES(?,?,'Observe the PR','','blocked',1,'2026-10-20T00:00:00Z','2026-10-20T00:00:00Z')`, attemptProject, jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO job_typed_blockers(project_id,job_id,id,kind,target_pull,target_repository)
	VALUES(?,?,'blocker-proof','ci',79,801)`, attemptProject, jobID); err != nil {
		t.Fatal(err)
	}
	var proof string
	f.e.pullBlockerObserver = func(_ context.Context, _ *sql.Tx, project string, repo, pull int64, state, ci string) error {
		if project == attemptProject && repo == 801 && pull == number && state == "open" {
			proof = ci
		}
		return nil
	}
	for range 2 {
		target, err := f.e.claimLifecycleLane(t.Context(), readers, s, lifecycleEnrichment)
		if err != nil || target == nil {
			t.Fatalf("missing observation target: %+v %v", target, err)
		}
		if err = f.e.observeLifecycleCohort(t.Context(), *target, readers, s); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(proof, blocking.HeadSHA) || strings.Contains(proof, strings.Repeat("a", 40)) {
		t.Fatalf("did not observe the unqueued PR's current comparison: %s", proof)
	}
	var found int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_current_pulls WHERE project_id=? AND number=?`, attemptProject, number).Scan(&found); err != nil || found != 0 {
		t.Fatalf("job observation enrolled a review queue entry: %d %v", found, err)
	}
}
