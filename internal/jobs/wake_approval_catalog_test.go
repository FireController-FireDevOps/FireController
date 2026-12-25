package jobs_test

import (
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestWakeApprovalLookupIndexPreservesOrdinarySharedHostOwners(t *testing.T) {
	a, project, _, first, second, _, _ := primaryFixture(t)
	ctx := t.Context()
	// An ordinary, non-unique lookup index does not add a write constraint.
	if _, err := a.store.DB().ExecContext(ctx, `CREATE INDEX wake_approval_host_lookup ON worker_host_wake_approvals(host)`); err != nil {
		t.Fatal(err)
	}
	if err := jobs.EnsureSchema(ctx, a.store); err != nil {
		t.Fatal(err)
	}
	if err := jobs.ValidateWakeApprovalLayout(ctx, a.store.DB(), true); err != nil {
		t.Fatal(err)
	}
	assertWakeApprovalLookupIndex(t, a.store.DB(), "wake_approval_host_lookup")
	base := "/api/v1/projects/" + project
	const host = "shared-host"
	owners := []struct{ worker, target string }{{first, "fixture-chat-one"}, {second, "fixture-chat-two"}}
	for _, pair := range owners {
		token := grantWakeConnector(t, a, project, pair.worker, "wake-credential-"+pair.target)
		path := base + "/workers/" + pair.worker + "/wake-location"
		progressOK(t, a.callWorker("PUT", path, token, pair.worker, "enroll-"+pair.target, map[string]string{
			"kind": "codex", "host": host, "target": pair.target,
		}), 200)
		approveTestWake(t, a, base, pair.worker, token, "approve-"+pair.target, host, pair.target)
	}
	for _, pair := range owners {
		token := "wake-credential-" + pair.target
		response := a.callWorker("GET", base+"/workers/"+pair.worker+"/wake-location", token, pair.worker, "", nil)
		progressOK(t, response, 200)
		var location client.WakeLocation
		decodeResponse(t, response, &location)
		if !location.HostWake || location.Host != host || location.Target != pair.target {
			t.Fatal("ordinary approved destination on the shared host was not retained")
		}
	}
}
