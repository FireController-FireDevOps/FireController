package reviewexec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLaneDiagnosticAndDecisionHistoryProjectReadDoesNotMutate(t *testing.T) {
	f := selectionFixture(t)
	mux := http.NewServeMux()
	f.e.Register(mux)
	before := selectionCounts(t, f)
	for _, suffix := range []string{"cli/diagnostics", "cli/decisions?limit=1"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/lanes/"+suffix, nil)
		req.Header.Set("Authorization", "Bearer "+f.reader)
		req.Header.Set("X-FC-Instance", f.store.InstanceID())
		req.Header.Set("X-FC-Worker", "selection-worker")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("%s status %d: %s", suffix, res.Code, res.Body)
		}
		if suffix == "cli/diagnostics" {
			var view LaneDiagnostic
			if json.Unmarshal(res.Body.Bytes(), &view) != nil || view.ProjectID != attemptProject || view.SourceComplete || view.SourceReason != "source_unavailable" || len(view.Candidates) != 2 || view.Candidates[1].LocalState != "unknown" {
				t.Fatal(view)
			}
		} else {
			var view SelectionDecisionHistory
			if json.Unmarshal(res.Body.Bytes(), &view) != nil || view.ProjectID != attemptProject || view.Items == nil || len(view.Items) != 0 {
				t.Fatal(view)
			}
		}
	}
	if after := selectionCounts(t, f); after != before {
		t.Fatal(before, after)
	}
}
