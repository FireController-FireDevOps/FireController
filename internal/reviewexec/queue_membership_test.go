package reviewexec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestExecutionQueuePublishesOneMembershipAndRollsBack(t *testing.T) {
	f := newAttemptFixture(t)
	engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	f.e = engine
	mux := http.NewServeMux()
	engine.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	base := "/api/v1/projects/" + attemptProject + "/reviews"
	configure := func(revision int64, queue []int64, paused bool) {
		t.Helper()
		configuration := Configuration{ExpectedRevision: &revision, CapabilityID: "test-capability", Mode: "stacked", Queue: queue, Channels: []string{"cli", "hosted"}, Paused: paused}
		r := f.request("POST", base+"/execution/configuration", f.admin, fmt.Sprintf("configure-%d", revision), encoded(configuration))
		if r.Code != http.StatusCreated {
			t.Fatalf("configure revision %d: %d %s", revision, r.Code, r.Body.String())
		}
	}
	change := func(token, key, action string, input QueueChange, status int) string {
		t.Helper()
		r := f.request("POST", base+"/execution/queue/"+action, token, key, encoded(input))
		if r.Code != status {
			t.Fatalf("queue %s: %d %s", action, r.Code, r.Body.String())
		}
		return r.Body.String()
	}
	read := func(query string, want []int64) reviews.QueueResponse {
		t.Helper()
		var queue reviews.QueueResponse
		projectionRead(t, f, "/queue"+query, &queue)
		got := make([]int64, 0, len(queue.Items))
		for _, pull := range queue.Items {
			got = append(got, pull.Number)
		}
		if !queue.Configured || !slices.Equal(got, want) {
			t.Fatalf("queue %s = %v, want %v", query, got, want)
		}
		return queue
	}
	checkSameVersion := func() {
		t.Helper()
		var configuration, delivery string
		if err := f.store.DB().QueryRow(`SELECT json_extract(c.body_json,'$.queue'),q.queue_version FROM review_workspace w
JOIN review_queue_snapshots q USING(project_id,snapshot_id)
JOIN review_execution_config c ON c.project_id=w.project_id
WHERE w.project_id=? ORDER BY c.revision DESC LIMIT 1`, attemptProject).Scan(&configuration, &delivery); err != nil || configuration != delivery {
			t.Fatalf("versions differ: configuration=%q delivery=%q err=%v", configuration, delivery, err)
		}
	}

	configure(0, []int64{2, 4}, false)
	pinned := read("?limit=1", []int64{2})
	if pinned.Cursor == "" || pinned.Items[0].State != "unknown" {
		t.Fatal(pinned)
	}
	checkSameVersion()

	first := QueueChange{ExpectedConfigurationRevision: 1, PullNumber: 3, Position: "first", ReviewClosed: true}
	change(f.reader, "reader-add", "add", first, http.StatusForbidden)
	admissionSQL(t, f, `CREATE TRIGGER fail_execution_queue BEFORE INSERT ON events WHEN NEW.event_type='reviews.rounds_configured'
BEGIN SELECT RAISE(ABORT,'round enrollment rollback'); END`)
	before := projectionDigest(t, f, "")
	change(f.writer, "add-closed", "add", first, http.StatusInternalServerError)
	if after := projectionDigest(t, f, ""); before != after {
		t.Fatal("failed enrollment left a Delivery snapshot")
	}
	checkSameVersion()
	admissionSQL(t, f, `DROP TRIGGER fail_execution_queue`)
	receipt := change(f.writer, "add-closed", "add", first, http.StatusCreated)
	if replay := change(f.writer, "add-closed", "add", first, http.StatusCreated); replay != receipt {
		t.Fatal("exact replay changed receipt")
	}
	afterAdd := read("", []int64{3, 2, 4})
	if c := roundRead(t, f, 3, "cli"); !c.Closed {
		t.Fatal("queue add exposed open review controls")
	}
	if historical := read("?cursor="+url.QueryEscape(pinned.Cursor), []int64{4}); historical.SnapshotID != pinned.SnapshotID {
		t.Fatal("current enrollment reset an existing cursor")
	}

	configure(2, []int64{3, 2, 4}, true)
	if read("", []int64{3, 2, 4}).SnapshotID != afterAdd.SnapshotID {
		t.Fatal("pause-only change wrote a Delivery snapshot")
	}
	checkSameVersion()

	change(f.writer, "reorder", "reorder", QueueChange{ExpectedConfigurationRevision: 3, Order: []int64{4, 3}}, http.StatusCreated)
	read("", []int64{4, 2, 3})
	change(f.writer, "remove", "remove", QueueChange{ExpectedConfigurationRevision: 4, PullNumber: 4, Reason: "defunct"}, http.StatusCreated)
	read("", []int64{2, 3})
	change(f.writer, "retired-add", "add", QueueChange{ExpectedConfigurationRevision: 5, PullNumber: 4}, http.StatusConflict)
	change(f.writer, "restore", "restore", QueueChange{ExpectedConfigurationRevision: 5, PullNumber: 4}, http.StatusCreated)
	read("", []int64{2, 3, 4})
	checkSameVersion()

	configure(6, []int64{}, true)
	read("", []int64{})
	checkSameVersion()
	if r := f.request("GET", base+"/pulls/4", f.reader, "", ""); r.Code != http.StatusOK {
		t.Fatalf("empty replacement lost retained detail: %d %s", r.Code, r.Body.String())
	}
	var execution ExecutionConfiguration
	if r := f.request("GET", base+"/execution/configuration", f.reader, "", ""); r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &execution) != nil || execution.Queue == nil || len(execution.Queue) != 0 {
		t.Fatalf("empty configuration was not readable: %d %s", r.Code, r.Body.String())
	}
	if configuredAttempts := attemptCount(t, f.store, "SELECT count(*) FROM review_operations"); configuredAttempts != 0 {
		t.Fatal("queue publication requested a review", configuredAttempts)
	}

	r := f.request("POST", base+"/queue/edits", f.admin, "second-authority", `{"expected_revision":6,"repository_id":801,"source":"fixture","queue":[],"order":[4]}`)
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "execution_queue_membership_required") {
		t.Fatalf("workspace edit changed canonical membership: %d %s", r.Code, r.Body.String())
	}
}

func TestIntegratedDeliveryAuthorityOnlyBootstrapsFromExactOrder(t *testing.T) {
	open := func(t *testing.T, dir string) *core.Store {
		t.Helper()
		store, err := core.Open(context.Background(), dir, reviews.WithIntegratedQueueAuthority())
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	f := attemptFixtureFromHTTP(t, newHTTPFixtureWithOpener(t, true, open))
	f.configure(t, attemptProject, "test-capability", 0, false)
	engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	engine.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	base := "/api/v1/projects/" + attemptProject + "/reviews"
	var revision int64
	observation := reviews.ObservationRequest{ExpectedRevision: &revision, RepositoryID: 801, Source: "fixture", ObservedAt: stamp(), Queue: []reviews.PullInput{projectionPull(2), projectionPull(4)}}
	observation.Queue = []reviews.PullInput{projectionPull(4), projectionPull(2)}
	response := f.request("POST", base+"/observations", f.admin, "misaligned-first-import", encoded(observation))
	if response.Code != http.StatusConflict {
		t.Fatalf("misaligned bootstrap: %d %s", response.Code, response.Body.String())
	}
	observation.Queue = []reviews.PullInput{projectionPull(2), projectionPull(4)}
	response = f.request("POST", base+"/observations", f.admin, "exact-first-import", encoded(observation))
	if response.Code != http.StatusCreated {
		t.Fatalf("matching bootstrap: %d %s", response.Code, response.Body.String())
	}
	before := projectionDigest(t, f, "")
	revision = 1
	observation.Queue = []reviews.PullInput{projectionPull(4), projectionPull(2)}
	response = f.request("POST", base+"/observations", f.admin, "mismatched-order", encoded(observation))
	if response.Code != http.StatusConflict || before != projectionDigest(t, f, "") {
		t.Fatalf("observation replaced integrated authority: %d %s", response.Code, response.Body.String())
	}
}

func TestFirstExecutionConfigurationPreservesStandaloneDeliveryOrder(t *testing.T) {
	f := newAttemptFixture(t)
	engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	engine.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	base := "/api/v1/projects/" + attemptProject + "/reviews"
	var zero int64
	observation := reviews.ObservationRequest{ExpectedRevision: &zero, RepositoryID: 801, Source: "fixture", ObservedAt: stamp(), Queue: []reviews.PullInput{projectionPull(2), projectionPull(4)}}
	r := f.request("POST", base+"/observations", f.admin, "standalone-delivery", encoded(observation))
	if r.Code != http.StatusCreated {
		t.Fatalf("standalone delivery: %d %s", r.Code, r.Body.String())
	}
	before := projectionDigest(t, f, "")
	config := Configuration{ExpectedRevision: &zero, CapabilityID: "test-capability", Mode: "stacked", Queue: []int64{4, 2}, Channels: []string{"cli"}, Paused: true}
	r = f.request("POST", base+"/execution/configuration", f.admin, "ordinary-configure-different", encoded(config))
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "execution_queue_adoption_required") {
		t.Fatalf("first configure changed established Delivery order: %d %s", r.Code, r.Body.String())
	}
	if before != projectionDigest(t, f, "") || attemptCount(t, f.store, "SELECT count(*) FROM review_execution_config") != 0 {
		t.Fatal("refused first configure left persisted changes")
	}
	config.Queue = []int64{2, 4}
	r = f.request("POST", base+"/execution/configuration", f.admin, "ordinary-configure-matching", encoded(config))
	if r.Code != http.StatusCreated || before != projectionDigest(t, f, "") {
		t.Fatalf("matching first configure did not preserve the exact Delivery snapshot: %d %s", r.Code, r.Body.String())
	}
}

func TestQueueAddTaperRequiresInitializedChannelControl(t *testing.T) {
	f := newAttemptFixture(t)
	engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	f.e = engine
	mux := http.NewServeMux()
	engine.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	base := "/api/v1/projects/" + attemptProject + "/reviews"
	revision := int64(0)
	cfg := Configuration{ExpectedRevision: &revision, CapabilityID: "test-capability", Mode: "stacked", Queue: []int64{2}, Channels: []string{"cli"}}
	if r := f.request("POST", base+"/execution/configuration", f.admin, "configure-cli-only", encoded(cfg)); r.Code != http.StatusCreated {
		t.Fatalf("configure CLI-only: %d %s", r.Code, r.Body.String())
	}

	taper := int64(3)
	add := QueueChange{ExpectedConfigurationRevision: 1, PullNumber: 4, Rounds: map[string]QueueAddRound{"hosted": {Taper: &taper}}}
	before := projectionDigest(t, f, "")
	r := f.request("POST", base+"/execution/queue/add", f.writer, "hosted-taper", encoded(add))
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "review_round_unconfigured") {
		t.Fatalf("queue add with an absent Hosted control: %d %s", r.Code, r.Body.String())
	}
	if after := projectionDigest(t, f, ""); after != before {
		t.Fatal("refused taper published a new queue projection")
	}
	for _, channel := range []string{"cli", "hosted"} {
		if c := roundRead(t, f, 4, channel); c.Configured {
			t.Fatalf("refused taper retained a %s control", channel)
		}
	}

	add.Rounds = map[string]QueueAddRound{"cli": {Taper: &taper}}
	r = f.request("POST", base+"/execution/queue/add", f.writer, "cli-taper", encoded(add))
	if r.Code != http.StatusCreated {
		t.Fatalf("queue add with a default-initialized CLI control: %d %s", r.Code, r.Body.String())
	}
	if c := roundRead(t, f, 4, "cli"); !c.Configured || c.Taper != taper || c.Minimum != 2 || c.Maximum != 6 || c.Closed {
		t.Fatalf("taper changed the default CLI allocation or closure: %+v", c)
	}
	if c := roundRead(t, f, 4, "hosted"); c.Configured {
		t.Fatal("CLI taper created a Hosted control")
	}
}
