package instancehealth_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestExplicitReportSurvivesOpeningInboxFailure(t *testing.T) {
	f := setup(t)
	f.route()
	reporter := "synthetic-report-durability-token"
	f.grant(f.other, reporter, "read", "write")
	worker := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Reporter"})
	report := "/api/v1/projects/" + f.other + "/workers/" + worker + "/health-issues/controller_fault"
	const detail = "synthetic retained worker report"
	db := f.store.DB()
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER fail_fixture_report_delivery BEFORE INSERT ON inbox_messages
 WHEN instr(NEW.body,'synthetic retained worker report')>0
 BEGIN SELECT RAISE(ABORT,'fixture inbox unavailable'); END`)
	before := len(pending(t, f.store, f.operator))
	w := f.do(http.MethodPut, report, reporter, worker, map[string]string{"state": "open", "detail": detail})
	var result instancehealth.ReportResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Issue == nil ||
		result.Outcome != "open" || result.Issue.Detail != detail || result.Issue.NotifiedAt != "" {
		t.Fatal("report not retained with pending delivery", w.Code, w.Body.String())
	}
	if got := len(pending(t, f.store, f.operator)); got != before {
		t.Fatal("failed inbox delivery was represented as a message", got-before)
	}
	var notified string
	if err := db.QueryRow(`SELECT notified_at FROM instance_health_issues WHERE id=? AND state='open'`, result.Issue.ID).Scan(&notified); err != nil || notified != "" {
		t.Fatal("committed report missing or marked notified", notified, err)
	}

	exec(`DROP TRIGGER fail_fixture_report_delivery`)
	monitor := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir})
	for i := 0; i < 2; i++ {
		if err := monitor.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	notices := pending(t, f.store, f.operator)
	if len(notices) != before+1 || !strings.Contains(notices[len(notices)-1], result.Issue.ID) {
		t.Fatal("monitor did not deliver the retained report exactly once", notices)
	}
	if err := db.QueryRow(`SELECT notified_at FROM instance_health_issues WHERE id=? AND state='open'`, result.Issue.ID).Scan(&notified); err != nil || notified == "" {
		t.Fatal("successful inbox delivery was not retained", notified, err)
	}
}
