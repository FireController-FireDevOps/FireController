package reviewexec

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestExecutionPauseOnlyRetainsDivergentQueueOrders(t *testing.T) {
	f := attemptProjectionFixture(t, false)
	base := "/api/v1/projects/" + attemptProject + "/reviews"
	// A prior standalone Delivery workflow may retain a different order
	// from legacy Execution configuration. Establish it by normal writes.
	observation := reviews.ObservationRequest{
		ExpectedRevision: adjudicationRevision(0), RepositoryID: 801,
		Source: "prior-standalone-delivery", ObservedAt: stamp(),
		Queue: []reviews.PullInput{projectionPull(4), projectionPull(2)},
	}
	if w := f.request("POST", base+"/observations", f.admin, "prior-delivery", encoded(observation)); w.Code != http.StatusCreated {
		t.Fatalf("observe previous Delivery order: %d %s", w.Code, w.Body.String())
	}
	engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	engine.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	read := func() (string, string, int64, int64, bool) {
		t.Helper()
		var execution, delivery string
		var deliveryRevision, executionRevision int64
		var paused bool
		err := f.store.DB().QueryRowContext(t.Context(), `SELECT coalesce(v.queue_json,json_extract(c.body_json,'$.queue')),
 dv.queue_json,w.revision,c.revision,json_extract(c.body_json,'$.paused')
 FROM review_workspace w JOIN review_queue_snapshots s USING(project_id,snapshot_id)
 JOIN review_queue_versions dv ON (dv.project_id,dv.id)=(s.project_id,s.queue_version)
 JOIN review_execution_config c ON c.project_id=w.project_id
 LEFT JOIN review_queue_versions v ON (v.project_id,v.id)=(c.project_id,json_extract(c.body_json,'$.queue'))
 WHERE w.project_id=? ORDER BY c.revision DESC LIMIT 1`, attemptProject).Scan(&execution, &delivery, &deliveryRevision, &executionRevision, &paused)
		if err != nil {
			t.Fatal(err)
		}
		return execution, delivery, deliveryRevision, executionRevision, paused
	}
	execBefore, deliveryBefore, deliveryRevision, revision, wasPaused := read()
	if execBefore != "[2,4]" || deliveryBefore != "[4,2]" || wasPaused {
		t.Fatal("fixture requires distinct exact retained orders", execBefore, deliveryBefore, wasPaused)
	}
	c := Configuration{ExpectedRevision: &revision, CapabilityID: "test-capability", Mode: "independent", Queue: []int64{2, 4}, Channels: []string{"cli", "hosted"}, Paused: true}
	endpoint := base + "/execution/configuration"
	members := attemptCount(t, f.store, "SELECT count(*) FROM review_queue_versions")
	ctrl := attemptCount(t, f.store, "SELECT count(*) FROM review_round_controls")
	w := f.request("POST", endpoint, f.admin, "pure-pause", encoded(c))
	var receipt Receipt
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Revision != revision+1 {
		t.Fatalf("pause control: %d %s", w.Code, w.Body.String())
	}
	if replay := f.request("POST", endpoint, f.admin, "pure-pause", encoded(c)); replay.Code != w.Code || replay.Body.String() != w.Body.String() {
		t.Fatal("pause replay changed the receipt")
	}
	if execAfter, deliveryAfter, dRev, eRev, paused := read(); execAfter != execBefore || deliveryAfter != deliveryBefore || dRev != deliveryRevision || eRev != revision+1 || !paused {
		t.Fatal("pause changed retained membership or failed to advance control revision")
	}
	if attemptCount(t, f.store, "SELECT count(*) FROM review_queue_versions") != members || attemptCount(t, f.store, "SELECT count(*) FROM review_round_controls") != ctrl {
		t.Fatal("pause changed membership history or enrolled rounds")
	}
	var eventCount int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM events
 WHERE event_type='reviews.configured' AND revision=? AND json_extract(payload_json,'$.paused')=1`,
		receipt.Revision).Scan(&eventCount); err != nil || eventCount != 1 {
		t.Fatalf("pause must append exactly one ordinary audit event: %d, %v", eventCount, err)
	}
	if w := f.request("POST", endpoint, f.admin, "stale-pause", encoded(c)); w.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", w.Code, w.Body.String())
	}
	c.ExpectedRevision = &receipt.Revision
	c.Queue = []int64{4, 2}
	c.Paused = false
	if w := f.request("POST", endpoint, f.admin, "not-pause-only", encoded(c)); w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "storage_unavailable") {
		t.Fatalf("pausing with a reordered queue must still use authority checks: %d %s", w.Code, w.Body.String())
	}
}
