package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

func TestGuardedHealthReportPinsAuthorizedProjectAndConfirmsReceipt(t *testing.T) {
	project := "project_" + strings.Repeat("a", 32)
	worker := "worker_" + strings.Repeat("b", 32)
	reference := "machine_" + strings.Repeat("c", 32)
	_, expected := healthidentity.Report(project, worker, "controller_fault", reference)
	for _, tc := range []struct {
		name, identity, returned string
		wantWrites               int64
		wantError                string
	}{
		{"exact", expected, expected, 1, ""},
		{"moved", "different", expected, 0, "health_report_target_changed"},
		{"missing", expected, "", 1, "invalid_response"},
		{"wrong", expected, "different", 1, "invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var puts atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/instance":
					handshake(w)
				case "/api/v1/projects/retained-project":
					if r.Method != http.MethodGet {
						t.Error("wrote through mutable handle")
					}
					write(w, 200, client.ProjectSummary{ID: project, Handle: "retained-project", Name: "fixture", RepositoryID: 4, Repository: "example/fixture"})
				case "/api/v1/projects/" + project + "/workers/" + worker + "/health-issues/controller_fault":
					puts.Add(1)
					if r.Method != http.MethodPut || r.Header.Get("Idempotency-Key") != "exact-key" || r.Header.Get(healthidentity.ReportIdentityHeader) != "1" {
						t.Error("guarded mutation lost exact request identity")
					}
					write(w, 200, client.HealthReport{Outcome: "unchanged", Identity: tc.returned})
				default:
					t.Error("unexpected route", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			b := binding(t, server.URL)
			b.Context.ProjectID, b.Context.WorkerID = "retained-project", worker
			c, err := client.New(t.Context(), b)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			identity, err := c.HealthReportIdentity(t.Context(), "", "controller_fault", reference)
			if err != nil || identity != expected || puts.Load() != 0 {
				t.Fatal("identity preflight", err)
			}
			out, err := c.ReportHealthIssueForIdentity(t.Context(), "exact-key", "", "controller_fault", "resolved", "", reference, tc.identity)
			if puts.Load() != tc.wantWrites {
				t.Fatal("unexpected PUT count", puts.Load())
			}
			if tc.wantError == "" {
				if err != nil || out.Identity != expected || out.Outcome != "unchanged" {
					t.Fatal("exact receipt refused", err)
				}
			} else {
				var failure *client.Error
				if out != (client.HealthReport{}) || !errors.As(err, &failure) || failure.Code != tc.wantError || failure.OutcomeUnknown != (tc.wantWrites != 0) {
					t.Fatal("guarded receipt was not refused with correct certainty", err)
				}
			}
		})
	}
}
