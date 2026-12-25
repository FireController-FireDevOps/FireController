package client_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestReviewDeferredChecksExactProjectAndSelectedPull(t *testing.T) {
	cases := []struct {
		name, project            string
		source, target, selected int64
		good                     bool
	}{
		{"source", "project-one", 29, 0, 29, true},
		{"receiver", "project-one", 28, 29, 29, true},
		{"other pull", "project-one", 28, 30, 29, false},
		{"other project", "project-other", 29, 0, 29, false},
		{"other selected pull", "project-one", 29, 0, 28, false},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/reviews/deferred" || r.URL.RawQuery != "limit=1&pull_number=29" {
					t.Errorf("unexpected retained read: %s %s", r.Method, r.URL)
					http.Error(w, "wrong request", 400)
					return
				}
				write(w, 200, client.ReviewDeferredFindings{
					ProjectID: row.project, PullNumber: row.selected, Total: 1,
					Items: []client.ReviewDeferredFinding{{
						PullNumber: row.source, TargetPullNumber: row.target, RunID: "review_run_" + strings.Repeat("a", 32),
					}},
				})
			}))
			defer server.Close()
			c := newClient(t, server)
			got, err := c.ReviewDeferred(t.Context(), client.ReviewDeferredOptions{PullNumber: 29, Limit: 1})
			if row.good && (err != nil || len(got.Items) != 1) || !row.good && (err == nil || len(got.Items) != 0) {
				t.Fatal(got, err)
			}
		})
	}
}
