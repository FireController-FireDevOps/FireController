package client_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/client"
	"github.com/benhook1013/FireController/internal/healthidentity"
)

func TestHealthReportReceiptsConfirmOrdinaryRequestedState(t *testing.T) {
	const worker, kind = "retained worker", "controller_fault"
	const reference = "review_operation_0123456789abcdef0123456789abcdef"
	const subject = "project-one/retained%20worker/" + reference
	for _, tc := range []struct {
		name, state, outcome string
		issue                bool
	}{
		{"open", "open", "open", true},
		{"resolve", "resolved", "resolved", true},
		{"no open issue to resolve", "resolved", "unchanged", false},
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
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.EscapedPath(), "/workers/retained%20worker/health-issues/controller_fault") {
					t.Error("health report used the wrong route")
				}
				write(w, http.StatusOK, report)
			}))
			defer server.Close()
			c := newClient(t, server)
			got, err := c.ReportHealthIssue(t.Context(), "report-receipt", worker, kind, tc.state, "Ordinary health sample", reference)
			if err != nil || got.Outcome != tc.outcome || (got.Issue != nil) != tc.issue {
				t.Fatalf("health report outcome did not confirm request: %+v, %v", got, err)
			}
		})
	}
}
