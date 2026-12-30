package instancehealth_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A project's coordinator gets the steps once for a problem it can clear in
// its own project, and the message goes away with the problem.
func TestCoordinatorIsToldHowToClearItsOwnProblem(t *testing.T) {
	f := setup(t)
	f.route()
	other := "/api/v1/projects/" + f.other
	coordinator := f.create(other+"/workers", map[string]any{"name": "Coordinator"})
	builder := f.create(other+"/workers", map[string]any{"name": "Builder"})
	if w := f.do(http.MethodPut, other+"/roles/coordinator", f.admin, "", map[string]any{"worker_id": coordinator, "expected_revision": 0}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	told := func(text string, total, waiting int) {
		t.Helper()
		var gotTotal, gotWaiting int
		if err := f.store.DB().QueryRow(`SELECT count(*),coalesce(sum(a.inactive=0),0) FROM inbox_messages m JOIN inbox_attention a ON a.project_id=m.project_id AND a.message_id=m.id
 WHERE m.recipient_worker_id=? AND instr(m.body,?)>0`, coordinator, text).Scan(&gotTotal, &gotWaiting); err != nil || gotTotal != total || gotWaiting != waiting {
			t.Fatalf("%q: %d messages, %d waiting, want %d and %d (%v)", text, gotTotal, gotWaiting, total, waiting, err)
		}
	}

	wake := func(worker, state string) {
		t.Helper()
		if w := f.do(http.MethodPut, other+"/workers/"+worker+"/health-issues/wake_failed", f.admin, "", map[string]string{"state": state, "detail": "the chat did not answer"}); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	wake(builder, "open")
	wake(builder, "open")
	told("worker_wake_location_claim", 1, 1)
	wake(builder, "resolved")
	told("worker_wake_location_claim", 1, 0)
	wake(coordinator, "open") // It would not read about itself.
	told("worker_wake_location_claim", 1, 0)

	if err := seedExecutionConfig(t.Context(), f.store.DB(), f.other); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	at := now.Format(time.RFC3339Nano)
	exec(`INSERT INTO review_operations (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
 VALUES ('op-partly',?,'',?,1,1,'hosted',?,'completed',1,'hosted_evidence_recovered','attempt-partly',?,?,'',1)`, f.other, builder, strings.Repeat("a", 40), at, at)
	exec(`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id) VALUES('attempt-partly','op-partly',?,'coderabbit','a','completed',3,'null','','')`, f.other)
	exec(`INSERT INTO review_execution_evidence(id,attempt_id,operation_id,project_id,body_json,fingerprint)
 VALUES('evidence-partly','attempt-partly','op-partly',?,json_object('capture',json_object('review',json_object('coverage_limits',json_array(?)))),'')`, f.other, "Part unread. "+reviewprovider.HostedFindingsMissing)
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }})
	for range 2 {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		told("review_hosted_unread_read (attempt_id attempt-partly)", 1, 1)
		now = now.Add(2 * time.Hour) // The alert's own text ages; the message is still the same one.
	}
	exec(`INSERT INTO review_hosted_unread_releases(attempt_id,project_id,operation_id,reason,actor_id,released_at) VALUES('attempt-partly',?,'op-partly','Recorded by hand.','principal_test',?)`, f.other, at)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	told("review_hosted_unread_read (attempt_id attempt-partly)", 1, 0)

	// An incomplete CLI review: whether its process ended decides the steps.
	old := now.Add(-3 * time.Hour).Format(time.RFC3339Nano)
	for i, ended := range []string{old, ""} {
		id := []string{"ended", "unseen"}[i]
		exec(`INSERT INTO review_operations (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
 VALUES (?1,?2,'',?3,1,?4,'cli',?5,'uncertain',1,'coverage_incomplete','attempt-'||?1,?6,?6,'',1)`, id, f.other, builder, 5+i, strings.Repeat("a", 40), old)
		exec(`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id) VALUES('attempt-'||?1,?1,?2,'coderabbit','a','uncertain',3,'null','','')`, id, f.other)
		exec(`INSERT INTO review_execution_evidence(id,attempt_id,operation_id,project_id,body_json,fingerprint) VALUES('evidence-'||?1,'attempt-'||?1,?1,?2,'{}','')`, id, f.other)
		exec(`INSERT INTO review_execution_reservations(attempt_id,provider,account,action_class,repository_id,pull_number,execution_ended_at) VALUES('attempt-'||?1,'coderabbit','a','cli',2,?2,?3)`, id, 5+i, ended)
	}
	for range 2 {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		told("operation_id ended), then settle it", 1, 1)
		told("so nothing is still running", 1, 1)
		told("so it may still be running", 1, 1)
		told("don't settle it on a guess", 1, 1)
		now = now.Add(2 * time.Hour)
	}

	// Unreadable CI: the number of PRs it hits changes from check to check.
	for _, pulls := range []int{1, 3} {
		if err := instancehealth.ReconcileCIReadFaults(t.Context(), f.store, now, reviewprovider.CIReadFault{Cause: "ci_provider_invalid_response_attempt", Pulls: pulls, Repositories: []string{"example/other"}, Since: now.Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
		told("pass that commit with review_ci_pass", 1, 1)
	}
}
