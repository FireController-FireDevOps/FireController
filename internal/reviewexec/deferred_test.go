package reviewexec

import (
	"fmt"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// Retained imported decisions can be read without changing the local writer's
// supported decision vocabulary or triggering a new provider operation.
func TestDeferredFindingReadUsesCurrentVersionAndProjectPull(t *testing.T) {
	f, _, evidence := projectionFixture(t)
	run := projectionRun(evidence)
	first := &run.Findings[0]
	first.Disposition, first.DecisionReason, first.Actor, first.DecidedAt = "deferred", "Useful later", "reviewer", run.FinishedAt
	run.Channel = "manual"
	publish := func(rev int64) {
		t.Helper()
		pull := projectionPull(2)
		pull.Runs = []reviews.RunInput{run}
		req := reviews.ObservationRequest{ExpectedRevision: &rev, RepositoryID: 801, Source: "deferred-retained-fixture", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Queue: []reviews.PullInput{pull}}
		w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, fmt.Sprintf("deferred-retained-fixture-%d", rev), encoded(req))
		if w.Code != 201 {
			t.Fatalf("publish version %d: %d %s", rev, w.Code, w.Body.String())
		}
	}
	publish(0)
	var list reviews.DeferredFindings
	projectionRead(t, f, "/deferred?pull_number=2", &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].PullNumber != 2 || list.Items[0].SourceRunID != evidence.ID || list.Items[0].Reason != "Useful later" {
		t.Fatal("missing exact retained decision", list)
	}
	projectionRead(t, f, "/deferred?pull_number=3", &list)
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatal("PR filter included another PR", list)
	}
	first.Disposition, first.DecisionReason = "rejected", "No longer applicable"
	publish(1)
	projectionRead(t, f, "/deferred", &list)
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatal("obsolete finding version remained visible", list)
	}

	first.Disposition, first.DecisionReason, first.Actor, first.DecidedAt = "routed", "", "", ""
	first.Route = &reviews.FindingRoute{
		ID: "review_route_00000000000000000000000000000001", TargetPullNumber: 3,
		Revision: 1, State: "active", Disposition: "deferred",
		Reason: "Defer at target", Actor: "reviewer", DecidedAt: run.FinishedAt,
	}
	publish(2)
	projectionRead(t, f, "/deferred?pull_number=3", &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].RouteID != first.Route.ID {
		t.Fatal("active routed deferral missing from target", list)
	}

	first.Route.State, first.Route.Revision = "superseded", 2
	publish(3)
	for _, path := range []string{"/deferred", "/deferred?pull_number=2", "/deferred?pull_number=3"} {
		projectionRead(t, f, path, &list)
		if list.Total != 0 || len(list.Items) != 0 {
			t.Fatalf("superseded routed deferral visible on %s: %+v", path, list)
		}
	}
}
