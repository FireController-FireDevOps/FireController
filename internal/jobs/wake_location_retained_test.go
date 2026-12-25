package jobs_test

import (
	"net/http"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestWorkerCanMaintainRetainedCodexLocation(t *testing.T) {
	for _, action := range []string{"clear", "replace"} {
		t.Run(action, func(t *testing.T) {
			a, project, _, worker, _, _, _ := primaryFixture(t)
			token := grantWakeConnector(t, a, project, worker, "retained-location-"+action)
			base := "/api/v1/projects/" + project
			path := base + "/workers/" + worker + "/wake-location"
			claim := func(target string) map[string]string {
				return map[string]string{"kind": "codex", "host": "test-host", "target": target}
			}
			read := func() (v client.WakeLocation) {
				resp := a.callWorker("GET", path, token, worker, "", nil)
				progressOK(t, resp, http.StatusOK)
				decodeResponse(t, resp, &v)
				return v
			}
			progressOK(t, a.callWorker("PUT", path, token, worker, "initial", claim("initial-thread")), http.StatusOK)
			before := read()
			// Data retained by an older installation, not submitted to a runtime.
			const legacy = "-archived-thread"
			if _, err := a.store.DB().ExecContext(t.Context(), "UPDATE worker_wake_locations SET target=? WHERE project_id=? AND worker_id=?", legacy, project, worker); err != nil {
				t.Fatal(err)
			}
			progressOK(t, a.call("GET", path, a.admin, "", nil), http.StatusForbidden)
			retained := read()
			if retained.Target != legacy || retained.Revision != before.Revision || retained.ClaimGeneration != before.ClaimGeneration || retained.HostWake {
				t.Fatalf("stored location is not readable as unapproved maintenance data: %+v", retained)
			}
			progressOK(t, a.callWorker("PUT", path, token, worker, "no-new-legacy", claim(legacy)), http.StatusBadRequest)
			progressOK(t, a.call("PUT", base+"/wake/approvals/"+worker, a.admin, "no-approval-legacy", map[string]any{
				"expected_revision": retained.Revision, "expected_claim_generation": retained.ClaimGeneration, "host": retained.Host, "target": retained.Target,
			}), http.StatusBadRequest)
			if action == "clear" {
				progressOK(t, a.callWorker("DELETE", path, token, worker, "clear-old", struct{}{}), http.StatusOK)
				if got := read(); got.Target != "" || got.Revision != 0 || got.HostWake {
					t.Fatalf("retained location not cleared: %+v", got)
				}
			} else {
				progressOK(t, a.callWorker("PUT", path, token, worker, "replace-old", claim("replacement-thread")), http.StatusOK)
				if got := read(); got.Target != "replacement-thread" || got.Revision != retained.Revision+1 || got.ClaimGeneration <= retained.ClaimGeneration || got.HostWake {
					t.Fatalf("replacement did not establish a fresh unapproved registration: %+v", got)
				}
			}
		})
	}
}
