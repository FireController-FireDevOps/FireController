package instancehealth_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestRunningHostedCheckAlertsItsCoordinatorOnce(t *testing.T) {
	f := setup(t)
	f.route()
	project := "/api/v1/projects/" + f.other
	coordinator := f.create(project+"/workers", map[string]any{"name": "Coordinator"})
	if w := f.do(http.MethodPut, project+"/roles/coordinator", f.admin, "", map[string]any{"worker_id": coordinator, "expected_revision": 0}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := seedExecutionConfig(t.Context(), f.store.DB(), f.other); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	at := now.Add(-90 * time.Minute).Format(time.RFC3339Nano)
	exec(`INSERT INTO review_operations(id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
 VALUES('op-running',?,'',?,1,3652,'hosted',?,'active',1,'trigger_recovered','attempt-running',?,?,'',1)`, f.other, coordinator, strings.Repeat("a", 40), at, at)
	exec(`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id)
 VALUES('attempt-running','op-running',?,'coderabbit','a','active',3,'null','','174')`, f.other)
	exec(`INSERT INTO review_activity_evidence(attempt_id,project_id,body_json)
 SELECT attempt_id,project_id,json_object('attempt_id',attempt_id,'head_sha',head_sha,'trigger_id','174','check_run_id',174,'check_started_at',?,'observed_at',?)
 FROM review_operations WHERE id='op-running'`, now.Add(-59*time.Minute).Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }})
	check := func(total, waiting int) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		var messages, pending, open int
		if err := f.store.DB().QueryRow(`SELECT count(*),coalesce(sum(a.inactive=0),0) FROM inbox_messages m JOIN inbox_attention a ON a.project_id=m.project_id AND a.message_id=m.id
 WHERE m.recipient_worker_id=? AND instr(m.body,'PR #3652')>0`, coordinator).Scan(&messages, &pending); err != nil {
			t.Fatal(err)
		}
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='stuck_review_operation' AND state='open' AND subject='op-running'`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if messages != total || pending != waiting || open != waiting {
			t.Fatalf("messages %d pending %d open %d, want %d/%d/%d", messages, pending, open, total, waiting, waiting)
		}
	}
	check(0, 0)
	now = now.Add(time.Minute)
	check(1, 1)
	now = now.Add(time.Hour)
	check(1, 1)
	exec(`UPDATE review_operations SET state='completed' WHERE id='op-running'`)
	exec(`UPDATE review_execution_attempts SET state='completed' WHERE id='attempt-running'`)
	exec(`INSERT INTO review_execution_evidence(id,attempt_id,operation_id,project_id,body_json,fingerprint)
 VALUES('evidence-running','attempt-running','op-running',?,json_object('capture',json_object('review',json_object('coverage_limits',json_array(?)))),'')`, f.other, "Part unread. "+reviewprovider.HostedFindingsMissing)
	check(2, 1)
	check(2, 1)
	var latest string
	if err := f.store.DB().QueryRow(`SELECT m.body FROM inbox_messages m JOIN inbox_attention a ON a.project_id=m.project_id AND a.message_id=m.id
 WHERE m.recipient_worker_id=? AND instr(m.body,'PR #3652')>0 AND a.inactive=0`, coordinator).Scan(&latest); err != nil || !strings.Contains(latest, "review_hosted_unread_read") {
		t.Fatal("waiting advice was not replaced by settlement steps", err)
	}
	exec(`INSERT INTO review_hosted_unread_releases(attempt_id,project_id,operation_id,reason,actor_id,released_at)
 VALUES('attempt-running',?,'op-running','Checked by hand.','principal_test',?)`, f.other, now.Format(time.RFC3339Nano))
	check(2, 0)
}
