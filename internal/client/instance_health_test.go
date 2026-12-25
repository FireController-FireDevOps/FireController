package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

func TestHealthUsesRetainedWorkerIdentity(t *testing.T) {
	const worker = "retained worker"
	const operator = "operator-a"
	project := "project_" + strings.Repeat("a", 32)
	settings := client.ReplaceHealthSettingsRequest{OperationsHomeProjectID: project, Operators: []string{operator}}
	if !settings.Valid() || !client.ValidHealthReportWorkerID(worker) {
		t.Fatal("valid health operator or retained report worker failed validation")
	}
	for _, operators := range [][]string{{operator, operator}, {strings.Repeat("x", 4097)}, {strings.Repeat("<", 4096)}} {
		if (client.ReplaceHealthSettingsRequest{OperationsHomeProjectID: project, Operators: operators}).Valid() {
			t.Fatal("settings accepted duplicate or oversized worker input")
		}
	}
	var settingsRequests, reportRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/instance":
			write(w, http.StatusOK, map[string]string{"instance_id": "instance-one"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/project-one":
			write(w, http.StatusOK, map[string]any{"id": "project-one", "handle": "operations", "name": "Operations", "github_repository_id": 0, "repository": ""})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/health/settings"):
			var into client.ReplaceHealthSettingsRequest
			if err := json.NewDecoder(r.Body).Decode(&into); err != nil || len(into.Operators) != 1 || into.Operators[0] != operator {
				t.Errorf("settings operator not sent: %+v, %v", into, err)
			}
			settingsRequests.Add(1)
			write(w, http.StatusOK, client.HealthSettings{OperationsHomeProjectID: project, Operators: []client.HealthOperator{{ProjectID: project, WorkerID: operator}}})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.EscapedPath(), "/workers/retained%20worker/health-issues/wake_failed"):
			reportRequests.Add(1)
			_, identity := healthidentity.Report("project-one", worker, "wake_failed", "")
			write(w, http.StatusOK, client.HealthReport{Outcome: "open", Identity: identity, Issue: &client.HealthIssue{
				ID: "health_issue_0123456789abcdef0123456789abcdef", Kind: "wake_failed",
				Subject: "project-one/retained%20worker", State: "open", Severity: "warning",
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c, err := client.New(t.Context(), binding(t, server.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReplaceHealthSettings(t.Context(), "settings-key", settings); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReportHealthIssue(t.Context(), "report-key", worker, "wake_failed", "open", "Fixture", ""); err != nil {
		t.Fatal(err)
	}
	if settingsRequests.Load() != 1 || reportRequests.Load() != 1 {
		t.Fatal("expected one settings and one report request")
	}
}
