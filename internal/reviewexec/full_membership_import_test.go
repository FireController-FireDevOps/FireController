package reviewexec

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestIntegratedFullObservationAndGuidedImportKeepLongExecutionMembership(t *testing.T) {
	open := func(t *testing.T, dir string) *core.Store {
		t.Helper()
		store, err := core.Open(t.Context(), dir, reviews.WithIntegratedQueueAuthority())
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	f := attemptFixtureFromHTTP(t, newHTTPFixtureWithOpener(t, true, open))
	engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	engine.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	base := "/api/v1/projects/" + attemptProject + "/reviews"

	order := make([]int64, 103)
	pulls := make([]reviews.PullInput, len(order))
	for i := range order {
		order[i] = int64(103 - i)
		pulls[i] = projectionPull(order[i])
	}
	zero := int64(0)
	config := Configuration{ExpectedRevision: &zero, CapabilityID: "test-capability", Mode: "stacked", Queue: order, Channels: []string{"cli"}, Paused: true}
	response := f.request("POST", base+"/execution/configuration", f.admin, "publish-long-order", encoded(config))
	if response.Code != http.StatusCreated {
		t.Fatalf("configure long order: %d %s", response.Code, response.Body.String())
	}

	readCurrent := func() (string, int64) {
		t.Helper()
		var configured, deliveryID, queue string
		var rev int64
		if err := f.store.DB().QueryRowContext(t.Context(), `SELECT json_extract(body_json,'$.queue')
 FROM review_execution_config WHERE project_id=? ORDER BY revision DESC LIMIT 1`, attemptProject).Scan(&configured); err != nil {
			t.Fatalf("read latest Execution configuration: %v", err)
		}
		err := f.store.DB().QueryRowContext(t.Context(), `SELECT v.id,v.queue_json,w.revision FROM review_workspace w
 JOIN review_queue_snapshots s USING(project_id,snapshot_id)
 JOIN review_queue_versions v ON (v.project_id,v.id)=(s.project_id,s.queue_version)
 WHERE w.project_id=?`, attemptProject).Scan(&deliveryID, &queue, &rev)
		var readOrder []int64
		if err != nil || configured == "" || configured != deliveryID || json.Unmarshal([]byte(queue), &readOrder) != nil || !reflect.DeepEqual(order, readOrder) {
			t.Fatalf("lost exact joint membership: latest Execution=%q Delivery=%q order=%q err=%v", configured, deliveryID, queue, err)
		}
		return configured, rev
	}

	queueID, rev := readCurrent()
	withRun := func(p *reviews.PullInput, label string) {
		p.Title = fmt.Sprintf("%s PR %d", label, p.Number)
		p.Runs = []reviews.RunInput{{SourceRunID: fmt.Sprintf("%s-run-%d", label, p.Number), Channel: "manual", HeadSHA: p.HeadSHA, Scope: "ordinary retained review", Outcome: "completed", Complete: true, StartedAt: "2026-01-01T00:00:00Z", FinishedAt: "2026-01-01T00:01:00Z"}}
		p.Attempts = []reviews.Attempt{{SourceAttemptID: fmt.Sprintf("%s-attempt-%d", label, p.Number), Channel: "cli", HeadSHA: p.HeadSHA, State: "prepared"}}
	}
	withRun(&pulls[0], "before")
	withRun(&pulls[102], "before")
	observation := reviews.ObservationRequest{ExpectedRevision: &rev, RepositoryID: 801, Source: "ordinary-import", ObservedAt: stamp(), Queue: pulls}
	response = f.request("POST", base+"/observations", f.admin, "full-observation", encoded(observation))
	if response.Code != http.StatusCreated {
		t.Fatalf("direct complete observation: %d %s", response.Code, response.Body.String())
	}
	idAfterDirect, directRevision := readCurrent()
	if directRevision != rev+1 || idAfterDirect != queueID {
		t.Fatal("direct observation moved exact membership or wrote multiple revisions")
	}
	withRun(&pulls[0], "after")
	withRun(&pulls[102], "after")
	observation.ExpectedRevision = &directRevision
	observation.ObservedAt = stamp()
	before := projectionDigest(t, f, "")
	nSnapshots := attemptCount(t, f.store, `SELECT count(*) FROM review_snapshots`)
	response = f.request("POST", base+"/import/preview", f.admin, "", encoded(observation))
	var preview reviews.ImportPreview
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &preview) != nil ||
		preview.Counts.Pulls != 103 || preview.Counts.Runs != 2 || preview.Counts.Attempts != 2 || preview.NativeCoverage {
		t.Fatalf("preview lost imported facts or minted native credit: %d %s", response.Code, response.Body.String())
	}
	if after := projectionDigest(t, f, ""); after != before || attemptCount(t, f.store, `SELECT count(*) FROM review_snapshots`) != nSnapshots {
		t.Fatal("preview was not read-only")
	}
	response = f.request("POST", base+"/import/apply", f.admin, "apply-full-observation", encoded(reviews.ImportApplyRequest{PreviewSHA256: preview.PreviewSHA256, Observation: observation}))
	if response.Code != http.StatusCreated {
		t.Fatalf("guided complete apply: %d %s", response.Code, response.Body.String())
	}
	idAfterApply, applyRevision := readCurrent()
	if idAfterApply != queueID || applyRevision != directRevision+1 || attemptCount(t, f.store, `SELECT count(*) FROM review_snapshots`) != nSnapshots+1 {
		t.Fatal("guided apply moved exact membership or wrote multiple snapshots")
	}
	for _, number := range []int64{order[0], order[102]} {
		var currentRun, currentAttempt, retainedRun string
		err := f.store.DB().QueryRow(`SELECT rv.source_run_id,av.source_attempt_id,
 (SELECT source_run_id FROM review_run_versions WHERE project_id=c.project_id AND pull_number=c.pull_number AND source_run_id=?)
 FROM review_current_runs c
 JOIN review_run_memberships rm ON (rm.project_id,rm.id,rm.start_revision)=(c.project_id,c.id,c.start_revision)
 JOIN review_run_versions rv ON (rv.project_id,rv.id,rv.version_revision)=(rm.project_id,rm.id,rm.version_revision)
 JOIN review_current_attempts ca ON (ca.project_id,ca.pull_number)=(c.project_id,c.pull_number)
 JOIN review_attempt_memberships am ON (am.project_id,am.source,am.source_attempt_id,am.start_revision)=(ca.project_id,ca.source,ca.source_attempt_id,ca.start_revision)
 JOIN review_attempt_versions av ON (av.project_id,av.source,av.source_attempt_id,av.version_revision)=(am.project_id,am.source,am.source_attempt_id,am.version_revision)
 WHERE c.project_id=? AND c.pull_number=?`, fmt.Sprintf("before-run-%d", number), attemptProject, number).Scan(&currentRun, &currentAttempt, &retainedRun)
		if err != nil || currentRun != fmt.Sprintf("after-run-%d", number) || currentAttempt != fmt.Sprintf("after-attempt-%d", number) || retainedRun != fmt.Sprintf("before-run-%d", number) {
			t.Fatalf("PR %d: lost current or prior evidence: %v (%q, %q, %q)", number, err, currentRun, currentAttempt, retainedRun)
		}
	}
}
