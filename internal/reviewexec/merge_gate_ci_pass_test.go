package reviewexec

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// Only the coordinator can pass a PR's CI, for the commit it has now, and
// never when FireController read a failure.
func TestMergeCIPassIsTheCoordinatorsForOneCommit(t *testing.T) {
	f := newAttemptFixture(t)
	head, next := strings.Repeat("c", 40), strings.Repeat("d", 40)
	seedOpenPull(t, f, attemptProject, 2, head, "main")
	pass := func(worker, commit, key string) (int, string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/ci-passes",
			strings.NewReader(`{"pull_number":2,"head_sha":"`+commit+`","reason":"Every required check passed on GitHub."}`))
		r.Header.Set("Authorization", "Bearer "+f.writer)
		r.Header.Set("X-FC-Worker", worker)
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.serveReview(w, r)
		return w.Code, w.Body.String()
	}
	passed := func(commit string) bool {
		t.Helper()
		got, err := f.e.MergeGateCIPassed(t.Context(), attemptProject, 2, commit)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	refused := func(worker, commit, key, code string) {
		t.Helper()
		if status, body := pass(worker, commit, key); status == http.StatusOK || !strings.Contains(body, code) {
			t.Fatalf("%s: %d %s", code, status, body)
		}
		if passed(commit) {
			t.Fatalf("%s still passed the commit", code)
		}
	}
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?1,'pass-lead','Lead'),(?1,'pass-builder','Builder')`, attemptProject)
	refused("pass-lead", head, "no-coordinator", "coordinator_required")
	admissionSQL(t, f, `INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES(?,'coordinator','pass-lead',1,'test','2026-12-24T00:00:00Z')`, attemptProject)
	refused("pass-builder", head, "not-coordinator", "coordinator_required")
	refused("pass-lead", next, "wrong-commit", "ci_pass_head_changed")
	admissionSQL(t, f, `UPDATE review_pull_versions SET ci_state='failure' WHERE project_id=? AND number=2`, attemptProject)
	refused("pass-lead", head, "red", "ci_pass_failed_checks")
	admissionSQL(t, f, `UPDATE review_pull_versions SET ci_state='unknown' WHERE project_id=? AND number=2`, attemptProject)

	for _, key := range []string{"first", "first", "again"} {
		if status, body := pass("pass-lead", head, key); status != http.StatusOK || !strings.Contains(body, `"worker_id":"pass-lead"`) {
			t.Fatal(status, body)
		}
	}
	if !passed(head) || passed(next) {
		t.Fatal("the pass must cover this commit only")
	}
	var rows, events int
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM review_merge_ci_passes),(SELECT count(*) FROM events WHERE event_type='review.merge_ci_passed')`).Scan(&rows, &events); err != nil || rows != 1 || events != 1 {
		t.Fatal(rows, events, err)
	}

	// Once the gate reads a failure the pass is gone, and only a new one counts.
	for range 2 {
		if err := f.e.MergeGateCIFailed(t.Context(), attemptProject, 2, head); err != nil || passed(head) {
			t.Fatal("a failed commit is still passed", err)
		}
	}
	if status, body := pass("pass-lead", head, "after-rerun"); status != http.StatusOK || !passed(head) {
		t.Fatal(status, body)
	}
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM review_merge_ci_passes),(SELECT count(*) FROM events WHERE event_type='review.merge_ci_pass_withdrawn')`).Scan(&rows, &events); err != nil || rows != 1 || events != 1 {
		t.Fatal(rows, events, err)
	}
}

// A requested source refresh that reads a failure ends the pass, like the
// regular PR check (TestLifecycleSyncCIUnknownNotRequiredAndComparisonChanges).
func TestSourceRefreshFailureEndsTheCIPass(t *testing.T) {
	f, _, _ := lifecycleFixture(t)
	pull := lifecyclePull(2)
	admissionSQL(t, f, `INSERT INTO review_merge_ci_passes(project_id,pull_number,head_sha,reason,worker_id,actor_id,passed_at) VALUES(?,2,?,'Checked.','lead','test','2026-12-24T00:00:00Z')`, attemptProject, pull.HeadSHA)
	for _, state := range []string{"unproven", "pending", "failed"} {
		err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			pins, err := reviews.PinSourceMetadata(ctx, tx, attemptProject, []int64{2})
			if err != nil {
				return err
			}
			plan := SourcePlan{Repository: reviewprovider.Repository{ID: 801}, Pull: pull}
			return publishSourceRefreshStatus(ctx, tx, core.Scope{ProjectID: attemptProject, PrincipalID: "service-test"}, 801, pins, plan, &reviewprovider.CIObservation{State: state}, nil, "")
		})
		if err != nil {
			t.Fatal(err)
		}
		if passed, err := f.e.MergeGateCIPassed(t.Context(), attemptProject, 2, pull.HeadSHA); err != nil || passed != (state != "failed") {
			t.Fatal(state, passed, err)
		}
	}
}
