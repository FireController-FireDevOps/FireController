package instancehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

func TestHealthReportIdentityMigratesProvenReceiptsAndExpiresUnproven(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.EnsureCurrentSchema(ctx, Domain, reportPredecessor, predecessorSchema, exactDefinition, nil); err != nil {
		t.Fatal(err)
	}
	const project = "project_fixture"
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,?,?,?)`, project, "Fixture", 1, "owner/fixture"); err != nil {
		t.Fatal(err)
	}
	admin, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	const kind = "controller_fault"
	in := reportRequest{State: "open", Detail: "Ordinary fixture report."}
	const body = `{"state":"open","detail":"Ordinary fixture report."}`
	mux := http.NewServeMux()
	Register(mux, store, nil)
	request := func(worker, key string) *http.Request {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+project+"/workers/"+worker+"/health-issues/"+kind, strings.NewReader(body)).WithContext(ctx)
		r.SetPathValue("project_id", project) // Also read without the mux.
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(admin)))
		r.Header.Set("X-FC-Worker", worker)
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	for index, worker := range []string{"worker-proven", "worker-unproven"} {
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO workers(project_id,id,name) VALUES(?,?,?)`, project, worker, worker); err != nil {
			t.Fatal(err)
		}
		scope, err := store.Scope(request(worker, "legacy-key"), "write")
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.Mutate(ctx, scope, core.Mutation{Operation: reportOperation, Target: worker + ":" + kind, Key: "legacy-key", Request: in}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			// The second retained episode has a normal repeat receipt, but
			// its older opening receipt is no longer retained.
			id, err := newIssueID()
			if err != nil {
				return nil, err
			}
			at := stamp(time.Date(2026, 12, 1, 0, index, 0, 0, time.UTC))
			i := Issue{ID: id, Kind: kind, Subject: project + "/" + worker, State: "open", Severity: "warning", FirstSeenAt: at, LastSeenAt: at, Occurrences: int64(index + 1), Detail: in.Detail}
			_, err = tx.ExecContext(ctx, `INSERT INTO instance_health_issues(`+issueColumns+`,clear_pushed_at)
 VALUES(?,?,?,?,?,?,?,?,?,'','',?,0,'','','')`, i.ID, i.Kind, i.Subject, i.Severity, i.State, i.FirstSeenAt, i.LastSeenAt, i.Occurrences, i.Detail, "")
			return ReportResult{Outcome: "open", Issue: &i}, err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, ddl := range []string{
		"ALTER TABLE instance_health_issues ADD COLUMN " + reportIdentityColumn,
		"DROP INDEX instance_health_issues_open",
		reportOpenIndex,
		reportQuotaIndex,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	if err := BackfillInstalledV7ReportIdentity(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE metadata SET value=? WHERE key=?", SchemaVersion, "schema:"+Domain); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnsureSchema(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	serve := func(worker string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, request(worker, "legacy-key"))
		return w
	}
	proven := serve("worker-proven")
	_, expected := healthidentity.Report(project, "worker-proven", kind, "")
	var result ReportResult
	if proven.Code != http.StatusOK || json.Unmarshal(proven.Body.Bytes(), &result) != nil || result.Identity != expected || result.Issue == nil || result.Issue.Occurrences != 1 {
		t.Fatalf("proven replay: status=%d, response=%+v", proven.Code, result)
	}
	expired := serve("worker-unproven")
	if expired.Code != http.StatusConflict || !strings.Contains(expired.Body.String(), "health_report_receipt_expired") {
		t.Fatalf("unproven replay: status=%d", expired.Code)
	}
	var open, closed, repeats int
	if err := store.DB().QueryRowContext(ctx, `SELECT sum(state='open'),sum(state='resolved'),sum(occurrences)
 FROM instance_health_issues WHERE kind=?`, kind).Scan(&open, &closed, &repeats); err != nil || open != 1 || closed != 1 || repeats != 3 {
		t.Fatalf("migration replay modified episodes: open=%d closed=%d occurrences=%d err=%v", open, closed, repeats, err)
	}
	longWorker := strings.Repeat("ordinary-retained-worker-", 12)
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO workers(project_id,id,name) VALUES(?,?,?)`, project, longWorker, "Long retained worker"); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := request(longWorker, "fresh-key")
	r.Header.Set("X-FC-Worker", "worker-proven")
	mux.ServeHTTP(w, r)
	_, expected = healthidentity.Report(project, longWorker, kind, "")
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Identity != expected || result.Issue == nil || len(result.Issue.Subject) > 160 {
		t.Fatalf("ordinary long retained identity did not report: status=%d", w.Code)
	}
}
