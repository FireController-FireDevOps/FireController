package reviewexec

import (
	"database/sql"
	"reflect"
	"testing"
)

func TestPrunableHostedAttemptsRetainsAllContinuationRoots(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	_, err = db.ExecContext(ctx, `
CREATE TABLE review_execution_attempts(id,project_id,operation_id,state);
CREATE TABLE review_operations(id,project_id,pull_number,state);
CREATE TABLE review_hosted_observations(attempt_id,position);
CREATE TABLE review_execution_transitions(attempt_id,created_at);
CREATE TABLE review_current_pulls(project_id,number,start_revision);
CREATE TABLE review_pull_memberships(project_id,number,start_revision,version_revision);
CREATE TABLE review_pull_versions(project_id,number,version_revision,state);
CREATE TABLE review_snapshots(project_id,revision,recorded_at);
CREATE TABLE review_hosted_continuations(root_attempt,project_id,child_operation);
INSERT INTO review_operations VALUES ('ordinary-op','p',1,'failed'),('pending-op','p',1,'failed'),('queued-op','p',1,'failed'),('held-op','p',1,'failed'),('completed-op','p',1,'failed'),('cancelled-op','p',1,'failed'),('failed-op','p',1,'failed'),('queued-child','p',1,'queued'),('held-child','p',1,'held'),('completed-child','p',1,'completed'),('cancelled-child','p',1,'cancelled'),('failed-child','p',1,'failed');
INSERT INTO review_execution_attempts SELECT replace(id,'-op','-root'),project_id,id,state FROM review_operations WHERE id LIKE '%-op';
INSERT INTO review_hosted_observations SELECT id,1 FROM review_execution_attempts;
INSERT INTO review_hosted_observations SELECT id,2 FROM review_execution_attempts;
INSERT INTO review_execution_transitions SELECT id,'2026-01-01T00:00:00Z' FROM review_execution_attempts;
INSERT INTO review_current_pulls VALUES ('p',1,1);
INSERT INTO review_pull_memberships VALUES ('p',1,1,1);
INSERT INTO review_pull_versions VALUES ('p',1,1,'closed');
INSERT INTO review_snapshots VALUES ('p',1,'2026-01-01T00:00:00Z');
INSERT INTO review_hosted_continuations VALUES ('pending-root','p',NULL),('queued-root','p','queued-child'),('held-root','p','held-child'),('completed-root','p','completed-child'),('cancelled-root','p','cancelled-child'),('failed-root','p','failed-child');`)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, prunableHostedAttempts, "", "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z", hostedObservationPruneBatch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, project string
		if err := rows.Scan(&id, &project); err != nil {
			t.Fatal(err)
		}
		if project != "p" {
			t.Fatal(project)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids, []string{"ordinary-root"}) {
		t.Fatalf("pruning candidates %v; expected only unreferenced ordinary root", ids)
	}
}
