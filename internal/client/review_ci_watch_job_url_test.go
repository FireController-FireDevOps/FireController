package client_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCIWatchFailedJobRepositoryURL(t *testing.T) {
	const root = "https://github.com/"
	const path = "/actions/runs/2/job/3"
	const valid = root + "owner/.github" + path
	for _, tc := range []struct {
		name, url string
		keep      bool
	}{
		{"dot repository", valid, true},
		{"longest name", root + "owner/." + strings.Repeat("a", 99) + path, true},
		{"too long", root + "owner/." + strings.Repeat("a", 100) + path, false},
		{"dot segment", root + "owner/." + path, false},
		{"parent segment", root + "owner/.." + path, false},
		{"encoded name", root + "owner/%2egithub" + path, false},
		{"owner", root + ".owner/repo" + path, false},
		{"host", "https://example.org/owner/.github" + path, false},
		{"query", valid + "?view=log", false},
		{"wrong run", root + "owner/.github/actions/runs/1/job/3", false},
		{"wrong job", root + "owner/.github/actions/runs/2/job/4", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin, response := ciWatchChangeSample()
			pin.AfterObservationKey = ""
			response.State, response.TimedOut = "failed", false
			item := &response.Targets[0]
			item.WaitingForChange = false
			item.FailureDetailState = "available"
			item.FailedJobTests = []client.CIWatchFailedJob{{
				WorkflowID: 1, RunID: 2, RunAttempt: 1, JobID: 3, CheckRunID: 4,
				GateCheckRunID: 81, Name: "Build", URL: tc.url, Tests: []string{"TestExample"},
			}}
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				w.Header().Set("X-FC-CI-Watch", "change-v3")
				write(w, 200, response)
			}))
			defer service.Close()
			got, err := newClient(t, service).WatchCIWithFailedJobs(t.Context(), []client.CIWatchTarget{pin}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.keep {
				item.FailureDetailState = "unavailable"
				item.FailedJobTests = nil
			}
			if !reflect.DeepEqual(got, response) {
				t.Fatalf("unexpected failure details or verdict: %+v", got)
			}
		})
	}
}
