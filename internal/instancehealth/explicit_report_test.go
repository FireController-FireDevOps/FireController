package instancehealth_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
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

func TestExplicitReportIdentityReceiptKeepsLegacyWireAndReplay(t *testing.T) {
	f := setup(t)
	f.route()
	reporter := "synthetic-exact-report-token"
	f.grant(f.other, reporter, "read", "write")
	worker := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Reporter"})
	handle, err := f.store.ProjectHandle(t.Context(), f.other)
	if err != nil || handle == f.other {
		t.Fatal("fixture needs separate project handle", handle, err)
	}
	ref := core.NewID("review_attempt")
	path := "/api/v1/projects/" + handle + "/workers/" + worker + "/health-issues/controller_fault"
	type receipt struct {
		instancehealth.ReportResult
		Identity string `json:"report_identity,omitempty"`
	}
	call := func(path, key, state, reference string, identified bool, wantStatus int) receipt {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"state": state, "detail": "synthetic exact report", "reference": reference})
		r := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+reporter)
		r.Header.Set("X-FC-Worker", worker)
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("Content-Type", "application/json")
		if identified {
			r.Header.Set("X-FC-Health-Report-Identity", "1")
		}
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		if w.Code != wantStatus {
			t.Fatal(w.Code, w.Body.String())
		}
		var result receipt
		if wantStatus == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal(w.Body.String())
		}
		if !identified && strings.Contains(w.Body.String(), `"report_identity"`) {
			t.Fatal("legacy wire shape changed", w.Body.String())
		}
		return result
	}
	_, want := healthidentity.Report(f.other, worker, "controller_fault", ref)
	legacy := call(path, "exact-open", "open", ref, false, 200)
	if legacy.Outcome != "open" || legacy.Issue == nil || legacy.Identity != "" {
		t.Fatal(legacy)
	}
	identified := call(path, "exact-open", "open", ref, true, 200)
	if identified.Identity != want || identified.Issue == nil || identified.Issue.ID != legacy.Issue.ID ||
		identified.Issue.Subject != f.other+"/"+worker+"/"+ref {
		t.Fatal("identity not bound to durable canonical project and issue", identified)
	}
	var subject, kind string
	var occurrences int64
	if err := f.store.DB().QueryRow(`SELECT subject,kind,occurrences FROM instance_health_issues WHERE id=?`, identified.Issue.ID).Scan(&subject, &kind, &occurrences); err != nil || subject != identified.Issue.Subject || kind != "controller_fault" || occurrences != 1 {
		t.Fatal("identity did not match retained issue or replay repeated mutation", subject, kind, occurrences, err)
	}
	if again := call(path, "exact-open", "open", ref, false, 200); again.Identity != "" || again.Issue == nil || again.Issue.ID != legacy.Issue.ID {
		t.Fatal("opting in changed legacy retry", again)
	}
	otherRef := core.NewID("review_attempt")
	call(path, "exact-open", "open", otherRef, true, 409)
	resolved := call(path, "exact-resolve", "resolved", ref, true, 200)
	if resolved.Identity != want || resolved.Issue == nil || resolved.Issue.ID != legacy.Issue.ID || resolved.Issue.State != "resolved" {
		t.Fatal("resolution identity changed", resolved)
	}
	unchanged := call(path, "exact-no-open", "resolved", ref, true, 200)
	if unchanged.Identity != want || unchanged.Outcome != "unchanged" || unchanged.Issue != nil {
		t.Fatal("unchanged exact lookup lost identity", unchanged)
	}
	// Different native reference remains distinct; invalid and foreign
	// identities cannot get a successful opt-in report.
	other := call(path, "exact-other", "open", otherRef, true, 200)
	_, otherWant := healthidentity.Report(f.other, worker, "controller_fault", otherRef)
	if other.Identity != otherWant || other.Identity == want || other.Issue == nil || other.Issue.ID == legacy.Issue.ID {
		t.Fatal("different reference collapsed", other)
	}
	call(path, "bad-reference", "open", "not-native", true, 400)
	call("/api/v1/projects/"+f.home+"/workers/"+worker+"/health-issues/controller_fault", "foreign", "open", ref, true, 403)
}
