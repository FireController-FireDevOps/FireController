package client_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestHealthMutationAcceptsSortedRosterAndSentReceipt(t *testing.T) {
	const project = "project_old"
	sent := []client.HealthOperator{
		{ProjectID: project, WorkerID: "operator-a"},
		{ProjectID: project, WorkerID: "operator-z"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/instance":
			write(w, http.StatusOK, map[string]string{"instance_id": "instance-one"})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/health/settings"):
			write(w, http.StatusOK, client.HealthSettings{OperationsHomeProjectID: project, Operators: sent})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/health/test-push"):
			write(w, http.StatusOK, map[string]string{"outcome": "sent"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	c, err := client.New(t.Context(), binding(t, server.URL))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := c.ReplaceHealthSettings(t.Context(), "healthy-settings-key", client.ReplaceHealthSettingsRequest{
		OperationsHomeProjectID: project,
		Operators:               []string{"operator-z", "operator-a"},
	})
	if err != nil || len(settings.Operators) != 2 || settings.Operators[0] != sent[0] || settings.Operators[1] != sent[1] {
		t.Fatalf("expected the ordinary sorted roster, got %+v; %v", settings, err)
	}
	push, err := c.HealthTestPush(t.Context(), "healthy-test-push-key")
	if err != nil || push["outcome"] != "sent" {
		t.Fatalf("expected a sent receipt, got %+v; %v", push, err)
	}
}

func TestHealthOperatorIdentityUsesInboxContract(t *testing.T) {
	req := client.ReplaceHealthSettingsRequest{
		OperationsHomeProjectID: "project_old",
		Operators:               []string{"operator-a"},
	}
	if !req.Valid() {
		t.Fatal("ordinary inbox identity should be an eligible operator")
	}
	req.Operators[0] = "operator a"
	if req.Valid() {
		t.Fatal("a retained worker that cannot receive inbox messages cannot be an operator")
	}
	if !client.ValidHealthReportWorkerID(req.Operators[0]) {
		t.Fatal("operator validation must not narrow the retained-worker report contract")
	}
}
