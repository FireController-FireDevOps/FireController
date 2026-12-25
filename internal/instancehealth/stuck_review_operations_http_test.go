package instancehealth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestStuckReviewRoutesOnlyExactOpenReviewReports(t *testing.T) {
	f := setup(t)
	worker := f.create("/api/v1/projects/"+f.home+"/workers", map[string]any{"name": "Reviewer"})
	otherWorker := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Other reviewer"})
	if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO review_execution_config(project_id,revision,body_json) VALUES (?,1,'{}')`, f.home); err != nil {
		t.Fatal(err)
	}
	id := func(prefix, pair string) string { return prefix + strings.Repeat(pair, 16) }
	op, attempt := id("review_operation_", "aa"), id("review_attempt_", "bb")
	separate := id("review_operation_", "cc")
	at := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339Nano)
	for _, row := range []struct{ op, channel, state, attempt string }{
		{op, "hosted", "active", attempt}, {separate, "cli", "queued", ""},
	} {
		if _, err := f.store.DB().Exec(`INSERT INTO review_operations
			(id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
			VALUES (?,?,'',?,1,71,?,?,?,1,'',?,?,?,'',1)`,
			row.op, f.home, worker, row.channel, strings.Repeat("a", 40), row.state, row.attempt, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.DB().Exec(`INSERT INTO review_execution_attempts
		(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id)
		VALUES (?,?,?,'coderabbit','account','active',1,'null','','')`, attempt, op, f.home); err != nil {
		t.Fatal(err)
	}
	report := func(project, worker, reference string) {
		t.Helper()
		response := f.do(http.MethodPut, "/api/v1/projects/"+project+"/workers/"+worker+"/health-issues/controller_fault", f.admin, "", map[string]string{"state": "open", "reference": reference, "detail": "same wording"})
		if response.Code != http.StatusOK {
			t.Fatalf("report: %d %s", response.Code, response.Body.String())
		}
	}
	report(f.home, worker, op)
	report(f.home, worker, attempt)
	report(f.home, worker, separate)
	report(f.other, otherWorker, op)
	monitor := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}})
	if err := monitor.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/projects/" + f.home + "/health/issues"
	for _, suffix := range []string{"?stuck_work=true", "?state=all&stuck_work=true"} {
		var list instancehealth.IssueList
		response := f.do(http.MethodGet, path+suffix, f.admin, "", nil)
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &list) != nil {
			t.Fatalf("list: %d %s", response.Code, response.Body.String())
		}
		var found []instancehealth.StuckWork
		all := map[string]instancehealth.Issue{}
		for _, item := range list.StuckWork {
			if item.Kind == "stuck_review_operation" {
				found = append(found, item)
			}
		}
		count := 0
		for _, item := range list.Issues {
			all[item.ID] = item
			if item.Kind == "controller_fault" {
				count++
			}
		}
		if len(found) != 1 || found[0].ProjectID != f.home || found[0].PullNumber != 71 ||
			found[0].Channel != "hosted" || found[0].OperationID != op || len(found[0].RelatedIssueIDs) != 2 ||
			all[found[0].IssueID].Subject != op || count != 4 {
			t.Fatalf("typed routing or underlying receipts differ: %+v faults=%d", found, count)
		}
		linked := map[string]bool{}
		for _, issueID := range found[0].RelatedIssueIDs {
			linked[all[issueID].Subject] = true
		}
		if !linked[f.home+"/"+worker+"/"+op] || !linked[f.home+"/"+worker+"/"+attempt] || len(linked) != 2 {
			t.Fatalf("unexpected associations: %v", linked)
		}
	}
	if raw := f.do(http.MethodGet, path, f.admin, "", nil); raw.Code != http.StatusOK ||
		strings.Contains(raw.Body.String(), "related_issue_ids") || strings.Contains(raw.Body.String(), "stuck_work") {
		t.Fatalf("legacy list shape changed: %d %s", raw.Code, raw.Body.String())
	}

	reader := "synthetic-stuck-work-home-reader"
	f.grant(f.home, reader, "read")
	if raw := f.do(http.MethodGet, path+"?stuck_work=true", reader, "", nil); raw.Code != http.StatusOK ||
		strings.Contains(raw.Body.String(), "stuck_work") || strings.Contains(raw.Body.String(), op) {
		t.Fatalf("unprivileged health projection disclosed review identity: %d %s", raw.Code, raw.Body.String())
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_operations SET attempt_id='' WHERE id=?`, op); err != nil {
		t.Fatal(err)
	}
	var after instancehealth.IssueList
	raw := f.do(http.MethodGet, path+"?stuck_work=true", f.admin, "", nil)
	if raw.Code != http.StatusOK || json.Unmarshal(raw.Body.Bytes(), &after) != nil ||
		len(after.StuckWork) != 1 || len(after.StuckWork[0].RelatedIssueIDs) != 1 {
		t.Fatalf("old attempt report stayed grouped after identity changed: %d %s", raw.Code, raw.Body.String())
	}
}
