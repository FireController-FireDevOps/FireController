package reviewexec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestLifecycleRechecksMergedPullForNewJobWait(t *testing.T) {
	f, s, clock := lifecycleFixture(t)
	f.e.pullBlockerObserver = jobs.ObservePullBlockers(nil)
	pull := lifecyclePull(2)
	pull.State, pull.Merged, pull.MergedAt = "closed", true, "2026-10-21T00:00:00Z"
	var calls int
	var failure error
	r := &sourceCITestReader{refreshTestReader: refreshTestReader{pull: func(context.Context, string, int64) (reviewprovider.Pull, error) {
		calls++
		return pull, failure
	}}}
	if !lifecycleTick(t, f, s, r) || lifecycleRead(t, f).State != "merged" {
		t.Fatal("missing initial observation")
	}
	clock.Add(time.Minute)
	if lifecycleTick(t, f, s, r) {
		t.Fatal("unexpected merged poll without a wait")
	}
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	registerSupervisorHTTP(f)
	const path = "/api/v1/projects/" + attemptProject + "/jobs"
	created := f.request(http.MethodPost, path, f.writer, "merge-job", `{"title":"Wait for the merge","brief":"","status":"active","worker_id":""}`)
	var receipt struct {
		ID string `json:"id"`
	}
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &receipt) != nil || receipt.ID == "" {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	jobID := receipt.ID
	add := func(revision int) {
		t.Helper()
		body := fmt.Sprintf(`{"expected_revision":%d,"status":"parked","add_blocker":{"kind":"pr_merged","pull_number":2}}`, revision)
		updated := f.request(http.MethodPatch, path+"/"+jobID, f.writer, fmt.Sprintf("merge-wait-%d", revision), body)
		if updated.Code != http.StatusOK {
			t.Fatalf("park: %d %s", updated.Code, updated.Body)
		}
	}
	waiting := func() int {
		t.Helper()
		var count int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM job_typed_blockers WHERE project_id=? AND job_id=?`, attemptProject, jobID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	add(1)
	before := calls
	if !lifecycleTick(t, f, s, r) || calls != before+1 || waiting() != 0 {
		t.Fatalf("new merge wait did not get a fresh check: %d reads, %d waits", calls-before, waiting())
	}
	var status string
	if err := f.store.DB().QueryRow(`SELECT status FROM jobs WHERE project_id=? AND id=?`, attemptProject, jobID).Scan(&status); err != nil || status != "parked" {
		t.Fatalf("status %q, error %v", status, err)
	}
	if lifecycleTick(t, f, s, r) {
		t.Fatal("continued checking after settlement")
	}
	add(3)
	failure = &reviewprovider.Error{Code: "provider_invalid_response"}
	if !lifecycleTick(t, f, s, r) || waiting() != 1 {
		t.Fatal("failed check should leave the new wait open")
	}
	if lifecycleTick(t, f, s, r) {
		t.Fatal("failed check retried without backoff")
	}
	failure = nil
	clock.Add(time.Minute)
	if !lifecycleTick(t, f, s, r) || waiting() != 0 {
		t.Fatal("did not settle after retry")
	}
}
