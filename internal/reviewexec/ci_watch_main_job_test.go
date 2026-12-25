package reviewexec

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type ciWatchMainJobStub struct {
	*ciWatchReader
}

func (r ciWatchMainJobStub) ObserveCIGateWithMainJobs(ctx context.Context, target reviewprovider.CITarget, gate string, ids, heads, historical []int64, jobs []reviewprovider.CIMainJobSelector) (reviewprovider.CIObservation, []reviewprovider.CIWorkflowFailure, error) {
	o, err := r.ObserveCIGate(ctx, target, gate)
	for _, job := range jobs {
		o.MainJobs = append(o.MainJobs, reviewprovider.CIMainJobObservation{
			CIMainJobSelector: job, RunID: 123, RunAttempt: 2, JobID: 456,
			RunURL: "https://github.com/owner/repo/actions/runs/123", Status: "running"})
	}
	return o, nil, err
}

func TestCIWatchMainJobStartsThroughHTTPWithoutPassingRequiredGate(t *testing.T) {
	f, s, _, base, _ := ciWatchFixture(t)
	base.states[42] = "pending"
	s.readers["test-capability"] = ciWatchMainJobStub{base}
	req := httptest.NewRequest("POST", "/api/v1/projects/"+attemptProject+"/reviews/ci/watch", strings.NewReader(
		`{"targets":[{"pull_number":42,"head_sha":"`+strings.Repeat("a", 40)+`","main_job":{"workflow_id":100,"name":"Smoke","return_on_start":true}}]}`))
	req.Header.Set("Authorization", "Bearer "+f.reader)
	req.Header.Set("Prefer", "wait=5")
	req.Header.Set("X-FC-CI-Watch", "change-v3")
	req.Header.Set("X-FC-CI-Workflow-Details", "4")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { f.handler.ServeHTTP(w, req); close(done) }()
	ciWatchRegistered(t, s, 1)
	watchTick(t, f, s)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not return when exact requested job started")
	}
	var value CIWatchResult
	if w.Code != 200 || w.Header().Get("X-FC-CI-Workflow-Details") != "4" || json.Unmarshal(w.Body.Bytes(), &value) != nil ||
		value.State != "started" || value.TimedOut || len(value.Targets) != 1 || value.Targets[0].State != "pending" {
		t.Fatal(w.Code, w.Body.String())
	}
	job := value.Targets[0].MainJob
	if job == nil || job.WorkflowID != 100 || job.Name != "Smoke" || job.RunID != 123 || job.RunAttempt != 2 || job.JobID != 456 ||
		job.RunURL != "https://github.com/owner/repo/actions/runs/123" || job.Status != "running" {
		t.Fatal("wrong exact run/job observation", job)
	}
	ciWatchRegistered(t, s, 0)
}

func TestCIWatchMainJobTransportRejectsUnnegotiatedOrUnknownFields(t *testing.T) {
	f, _, _, _, _ := ciWatchFixture(t)
	for _, test := range []struct{ version, field string }{
		{"3", `{"workflow_id":100,"name":"Smoke","return_on_start":true}`},
		{"4", `{"workflow_id":100,"name":"Smoke","dispatch":true}`},
		{"4", `{"workflow_id":100,"name":"Smoke","return_on_start":null}`},
	} {
		req := httptest.NewRequest("POST", "/api/v1/projects/"+attemptProject+"/reviews/ci/watch", strings.NewReader(
			`{"targets":[{"pull_number":42,"head_sha":"`+strings.Repeat("a", 40)+`","main_job":`+test.field+`}]}`))
		req.Header.Set("Authorization", "Bearer "+f.reader)
		req.Header.Set("Prefer", "wait=0")
		req.Header.Set("X-FC-CI-Watch", "change-v3")
		req.Header.Set("X-FC-CI-Workflow-Details", test.version)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		if w.Code != 400 {
			t.Fatalf("unexpected acceptance: %d %s", w.Code, w.Body.String())
		}
	}
}
