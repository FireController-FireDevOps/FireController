package client_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestSelectionComparisonUsesValidatedBoundHistoryPage(t *testing.T) {
	makeRow := func(sequence int64, reason string) client.ReviewSelectionDecision {
		return client.ReviewSelectionDecision{
			Sequence: sequence, Phase: "automatic_plan", Outcome: "no_new_intent",
			FirstSeenAt: "2026-12-20T07:00:00Z", LastSeenAt: "2026-12-20T07:00:00Z",
			Occurrences: 1, Candidates: []client.ReviewSelectionCandidateDecision{
				{PullNumber: 8, Outcome: "held", Reason: reason},
			},
		}
	}
	calls := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/instance") {
			handshake(w)
			return
		}
		calls <- r.Method + " " + r.URL.RequestURI()
		write(w, 200, client.ReviewSelectionDecisionHistory{
			ProjectID: "project-one", Channel: "cli", RetentionDays: 7, MaximumEntries: 256,
			Items: []client.ReviewSelectionDecision{makeRow(12, "parent_moved"), makeRow(9, "cooldown")},
		})
	}))
	defer srv.Close()
	c := newClient(t, srv)
	page, err := c.ReviewSelectionDecisionHistory(t.Context(), "cli", 13, 2)
	if err != nil {
		t.Fatal(err)
	}
	result, err := page.ComparePull(8, 9, 12)
	if err != nil || result.CandidateChange != "changed" || len(result.ChangedFields) != 1 ||
		result.ChangedFields[0] != "candidate.reason" {
		t.Fatalf("wrong candidate comparison: %+v, %v", result, err)
	}
	if len(calls) != 1 || <-calls != "GET /api/v1/projects/project-one/reviews/lanes/cli/decisions?before=13&limit=2" {
		t.Fatal("comparison did not use exactly one scoped history GET")
	}
}
