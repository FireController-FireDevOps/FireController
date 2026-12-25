package reviewexec

import (
	"net/http"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestLifecycleRotatesPastFirstHundredAndPreservesHint(t *testing.T) {
	open := func(t *testing.T, dir string) *core.Store {
		t.Helper()
		store, err := core.Open(t.Context(), dir, reviews.WithIntegratedQueueAuthority())
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	f := attemptFixtureFromHTTP(t, newHTTPFixtureWithOpener(t, true, open))
	var err error
	f.e, err = New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	f.e.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	base := "/api/v1/projects/" + attemptProject + "/reviews"
	order := make([]int64, 103)
	pulls := make([]reviews.PullInput, len(order))
	for i := range order {
		order[i] = int64(len(order) - i)
		pulls[i] = projectionPull(order[i])
	}
	config := Configuration{ExpectedRevision: adjudicationRevision(0), CapabilityID: "test-capability", Mode: "stacked", Queue: order, Channels: []string{"cli"}, Paused: true}
	if w := f.request("POST", base+"/execution/configuration", f.admin, "lifecycle-long-order", encoded(config)); w.Code != http.StatusCreated {
		t.Fatalf("configure: %d %s", w.Code, w.Body.String())
	}
	var revision int64
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT revision FROM review_workspace WHERE project_id=?", attemptProject).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	obs := reviews.ObservationRequest{ExpectedRevision: &revision, RepositoryID: 801, Source: "ordinary-lifecycle", ObservedAt: stamp(), Queue: pulls}
	if w := f.request("POST", base+"/observations", f.admin, "lifecycle-long-observation", encoded(obs)); w.Code != http.StatusCreated {
		t.Fatalf("observe: %d %s", w.Code, w.Body.String())
	}

	clock := &lifecycleTestClock{now: time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)}
	options, err := lifecycleOptions([]LifecycleSyncOptions{{Now: clock.Now}})
	if err != nil {
		t.Fatal(err)
	}
	s := newLifecycleSchedule(options)
	attachLifecycleHints(t, f, s)
	readers := map[string]TargetReader{"test-capability": &sourceCITestReader{}}
	tail := order[100]
	key := lifecycleKey{attemptProject, tail}
	for _, n := range order[:100] {
		s.due[lifecycleKey{attemptProject, n}] = lifecycleDue{next: clock.Now().Add(time.Hour), enrichmentNext: clock.Now().Add(time.Hour)}
	}
	// The metadata tail is not periodically due; an authenticated matched
	// hint should survive the idle window and be claimed on the next sweep.
	s.due[key] = lifecycleDue{next: clock.Now().Add(time.Hour)}
	hintLifecycle(t, f, githubhook.Hint{RepositoryID: 801, PullNumbers: []int64{tail}, Metadata: true})
	if target, err := f.e.claimLifecycleLane(t.Context(), readers, s, lifecycleMetadata); target != nil || err != nil {
		t.Fatal("first window should be idle", target, err)
	}
	if s.due[key].hints[lifecycleMetadata].wanted != 1 {
		t.Fatal("idle window dropped the tail hint")
	}
	target, err := f.e.claimLifecycleLane(t.Context(), readers, s, lifecycleMetadata)
	if err != nil || target == nil || target.number != tail || target.hintGeneration != 1 {
		t.Fatal("tail metadata hint not claimed", target, err)
	}
	s.finish(*target, "open", target.comparison.head, false, false, nil)

	// The enrichment lane independently reaches the same tail without
	// depending on a hint or consulting a source reader.
	if target, err := f.e.claimLifecycleLane(t.Context(), readers, s, lifecycleEnrichment); target != nil || err != nil {
		t.Fatal("first enrichment window should be idle", target, err)
	}
	target, err = f.e.claimLifecycleLane(t.Context(), readers, s, lifecycleEnrichment)
	if err != nil || target == nil || target.number != tail || target.hintGeneration != 0 {
		t.Fatal("tail periodic enrichment not claimed", target, err)
	}
	s.finish(*target, "open", target.comparison.head, false, false, nil)
}
