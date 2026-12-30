package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestHealthMutationReceiptsConfirmTheRequestedOutcome(t *testing.T) {
	var reply any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		write(w, 200, reply)
	}))
	defer server.Close()
	c := newClient(t, server)
	unknown := func(err error) {
		t.Helper()
		var failure *client.Error
		if !errors.As(err, &failure) || !failure.OutcomeUnknown || failure.Code != "invalid_response" {
			t.Fatalf("expected unknown outcome, got %v", err)
		}
	}
	reply = map[string]string{"outcome": "ignored"}
	_, err := c.HealthTestPush(t.Context(), "test")
	unknown(err)
	reply = map[string]string{"outcome": "sent"}
	if _, err := c.HealthTestPush(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	worker := "worker_" + strings.Repeat("a", 32)
	report := func(state string) error {
		_, err := c.ReportHealthIssue(t.Context(), "report", worker, "controller_fault", state, "detail", "")
		return err
	}
	reply = client.HealthReport{Outcome: "unchanged"}
	unknown(report("open"))
	if err := report("resolved"); err != nil {
		t.Fatal(err)
	}
	issue := client.HealthIssue{ID: "health_issue_" + strings.Repeat("a", 32), Kind: "controller_fault", State: "resolved", Severity: "warning", Occurrences: 1}
	reply = client.HealthReport{Outcome: "open", Issue: &issue}
	unknown(report("open"))
	issue.State = "open"
	if err := report("open"); err != nil {
		t.Fatal(err)
	}
	issue.State = "resolved"
	issue.Occurrences = 0
	reply = issue
	_, err = c.ResolveHealthIssue(t.Context(), "resolve", issue.ID, "Done")
	unknown(err)
}
