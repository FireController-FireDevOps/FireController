package reviewexec

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestIntegratedFirstObservationPublishesExactLinkedTopology(t *testing.T) {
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
	path := "/api/v1/projects/" + attemptProject + "/reviews"
	var previousSnapshot string
	for revision := int64(0); revision < 3; revision++ {
		observation := reviews.ObservationRequest{
			ExpectedRevision: &revision, RepositoryID: 801, Source: "fixture", ObservedAt: stamp(),
			Queue: []reviews.PullInput{projectionPull(2), projectionPull(4)},
		}
		// The ongoing writer refreshes an enrolled queue; only execution queue
		// operations can change its members or their order.
		if revision >= 1 {
			observation.Queue[0].Title = "Updated retained pull"
		}
		// The third payload repeats the prior observation's facts with a
		// different key and current revision, so it skips ordinary pull staging.
		key := []string{"bootstrap", "ordinary-next", "ordinary-identical"}[revision]
		response := f.request("POST", path+"/observations", f.admin, key, encoded(observation))
		if response.Code != http.StatusCreated {
			t.Fatalf("observation %d: %d %s", revision, response.Code, response.Body.String())
		}
		var queue reviews.QueueResponse
		projectionRead(t, f, "/queue", &queue)
		var order []int64
		for _, pull := range queue.Items {
			order = append(order, pull.Number)
		}
		if !queue.Configured || queue.Revision != revision+1 || queue.SnapshotID == "" ||
			queue.SnapshotID == previousSnapshot || !slices.Equal(order, []int64{2, 4}) {
			t.Fatalf("observation %d did not advance linked queue at unchanged order: %+v", revision, queue)
		}
		if queue.Items[0].Title != observation.Queue[0].Title {
			t.Fatalf("observation %d did not publish refreshed pull title", revision)
		}
		previousSnapshot = queue.SnapshotID
	}
	appendPull := QueueChange{ExpectedConfigurationRevision: 1, PullNumber: 6, Position: "last"}
	response := f.request("POST", path+"/execution/queue/add", f.admin, "ordinary-enroll-next", encoded(appendPull))
	if response.Code != http.StatusCreated {
		t.Fatalf("ordinary queue append: %d %s", response.Code, response.Body.String())
	}
	var queue reviews.QueueResponse
	projectionRead(t, f, "/queue", &queue)
	var order []int64
	for _, pull := range queue.Items {
		order = append(order, pull.Number)
	}
	if !queue.Configured || queue.SnapshotID == previousSnapshot || !slices.Equal(order, []int64{2, 4, 6}) || queue.Items[0].Title != "Updated retained pull" {
		t.Fatalf("ordinary queue append changed retained membership/facts: %+v", queue)
	}
}
