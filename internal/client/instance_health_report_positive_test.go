package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

func TestHealthReportReceiptsConfirmOrdinaryRequestedState(t *testing.T) {
	const worker, kind = "retained worker", "controller_fault"
	const reference = "review_operation_0123456789abcdef0123456789abcdef"
	const subject = "project-one/retained%20worker/" + reference
	for _, tc := range []struct {
		name, selector, state, outcome string
		issue                          bool
	}{
		{"canonical open", "project-one", "open", "open", true},
		{"handle open", "operations", "open", "open", true},
		{"resolve", "project-one", "resolved", "resolved", true},
		{"no open issue to resolve", "operations", "resolved", "unchanged", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := client.HealthReport{Outcome: tc.outcome}
			if tc.issue {
				_, report.Identity = healthidentity.Report("project-one", worker, kind, reference)
				report.Issue = &client.HealthIssue{
					ID: "health_issue_0123456789abcdef0123456789abcdef", Kind: kind, State: tc.state, Subject: subject, Severity: "warning",
					FirstSeenAt: "2026-12-11T01:00:00Z", LastSeenAt: "2026-12-11T01:00:00Z", Occurrences: 1, Detail: "Ordinary health sample",
				}
				if tc.state == "resolved" {
					report.Issue.ResolvedAt = "2026-12-11T01:01:00Z"
				}
			}
			var lookup, mutation atomic.Int32
			selected := "/api/v1/projects/" + tc.selector
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == selected {
					if r.Header.Get("X-FC-Worker") != "worker-one" || r.Header.Get("Idempotency-Key") != "" {
						t.Error("project lookup was not an ordinary scoped read")
					}
					lookup.Add(1)
					write(w, http.StatusOK, map[string]any{"id": "project-one", "handle": "operations", "name": "Operations", "github_repository_id": 0, "repository": ""})
					return
				}
				if r.Method != http.MethodPut || r.URL.EscapedPath() != selected+"/workers/retained%20worker/health-issues/controller_fault" ||
					r.Header.Get("Idempotency-Key") != "report-receipt" || lookup.Load() != 1 {
					t.Error("health report used the wrong route")
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 3 ||
					body["state"] != tc.state || body["detail"] != "Ordinary health sample" || body["reference"] != reference {
					t.Error("health report did not preserve the request body", err)
				}
				mutation.Add(1)
				write(w, http.StatusOK, report)
			}))
			defer server.Close()
			bound := binding(t, server.URL)
			bound.Context.ProjectID = tc.selector
			c, err := client.New(t.Context(), bound)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			got, err := c.ReportHealthIssue(t.Context(), "report-receipt", worker, kind, tc.state, "Ordinary health sample", reference)
			if err != nil || got.Outcome != tc.outcome || (got.Issue != nil) != tc.issue || lookup.Load() != 1 || mutation.Load() != 1 {
				t.Fatalf("health report outcome did not confirm request: %+v, %v", got, err)
			}
		})
	}
}
