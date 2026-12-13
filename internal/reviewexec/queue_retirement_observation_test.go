package reviewexec

import (
	"net/http"
	"testing"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/reviews"
)

func TestIntegratedExecutionRetirementSurvivesUnrelatedFullObservation(t *testing.T) {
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
	post := func(path, token, key string, payload any) {
		t.Helper()
		r := f.request("POST", base+path, token, key, encoded(payload))
		if r.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", path, r.Code, r.Body.String())
		}
	}
	const retiredNumber, remainingNumber = 21, 22
	zero := int64(0)
	post("/execution/configuration", f.admin, "retirement-queue", Configuration{
		ExpectedRevision: &zero, CapabilityID: "test-capability", Mode: "stacked",
		Queue: []int64{retiredNumber, remainingNumber}, Channels: []string{"cli"},
	})
	var rev int64
	readRevision := func() {
		t.Helper()
		if err := f.store.DB().QueryRow(`SELECT revision FROM review_workspace WHERE project_id=?`, attemptProject).Scan(&rev); err != nil {
			t.Fatal(err)
		}
	}
	readRevision()
	target, remaining := projectionPull(retiredNumber), projectionPull(remainingNumber)
	target.Attempts = []reviews.Attempt{{SourceAttemptID: "retained-prepared-attempt", Channel: "cli", HeadSHA: target.HeadSHA, State: "prepared"}}
	observation := reviews.ObservationRequest{
		ExpectedRevision: &rev, RepositoryID: 801, Source: "ordinary-delivery", ObservedAt: stamp(),
		Queue: []reviews.PullInput{target, remaining},
	}
	post("/observations", f.admin, "seed-retirement-history", observation)
	post("/execution/queue/remove", f.writer, "retire-target", QueueChange{
		ExpectedConfigurationRevision: 1, PullNumber: retiredNumber, Reason: "defunct",
	})

	readRetirement := func() (int64, string) {
		t.Helper()
		var start int64
		var reason string
		if err := f.store.DB().QueryRow(`SELECT r.start_revision,v.reason FROM review_current_retired r
 JOIN review_retired_memberships m ON (m.project_id,m.number,m.start_revision)=(r.project_id,r.number,r.start_revision)
 JOIN review_retired_versions v ON (v.project_id,v.number,v.version_revision)=(m.project_id,m.number,m.version_revision)
 WHERE r.project_id=? AND r.number=?`, attemptProject, retiredNumber).Scan(&start, &reason); err != nil {
			t.Fatal("expected current retirement", err)
		}
		return start, reason
	}
	assertParent := func(want int64) {
		t.Helper()
		var selected int64
		if err := f.store.DB().QueryRow(`SELECT v.delivery_selected FROM review_current_pulls p
 JOIN review_pull_memberships m ON (m.project_id,m.number,m.start_revision)=(p.project_id,p.number,p.start_revision)
 JOIN review_pull_versions v ON (v.project_id,v.number,v.version_revision)=(m.project_id,m.number,m.version_revision)
 WHERE p.project_id=? AND p.number=?`, attemptProject, retiredNumber).Scan(&selected); err != nil || selected != want {
			t.Fatalf("retained pull selection = %d, want %d: %v", selected, want, err)
		}
	}
	start, reason := readRetirement()
	if reason != "defunct" {
		t.Fatal("retirement reason changed", reason)
	}
	readRevision()
	remaining.Title = "Updated only the remaining selected PR"
	observation.ObservedAt, observation.Queue = stamp(), []reviews.PullInput{remaining}
	post("/observations", f.admin, "unrelated-matched-observation", observation)
	if got, why := readRetirement(); got != start || why != reason {
		t.Fatalf("unrelated observation changed retirement interval/reason: %d/%s", got, why)
	}
	assertParent(0)
	var retainedAttempt int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_current_attempts WHERE project_id=? AND pull_number=? AND source_attempt_id='retained-prepared-attempt'`, attemptProject, retiredNumber).Scan(&retainedAttempt); err != nil || retainedAttempt != 1 {
		t.Fatalf("retired parent's ordinary attempt not retained: %d (%v)", retainedAttempt, err)
	}

	post("/execution/queue/restore", f.writer, "explicitly-restore-target", QueueChange{ExpectedConfigurationRevision: 2, PullNumber: retiredNumber})
	assertParent(1)
	if n := attemptCount(t, f.store, `SELECT count(*) FROM review_current_retired`); n != 0 {
		t.Fatalf("explicit restore left the retirement current: %d", n)
	}
	if n := attemptCount(t, f.store, `SELECT count(*) FROM review_retired_versions`); n != 1 {
		t.Fatalf("explicit restore deleted historical retirement: %d", n)
	}
}
