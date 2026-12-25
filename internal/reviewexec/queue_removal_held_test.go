package reviewexec

import (
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestQueueRemovalProtectsOnlyCurrentlyReservedHeldOperation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reservation string
		protected   bool
	}{
		{name: "reserved current", reservation: "current", protected: true},
		{name: "retained older reservation", reservation: "older"},
		{name: "unreserved current"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAttemptFixture(t)
			engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
			if err != nil {
				t.Fatal(err)
			}
			const pull = 2
			previous := int64(0)
			configuration := Configuration{
				ExpectedRevision: &previous, CapabilityID: "test-capability",
				Mode: "independent", Queue: []int64{pull}, Channels: []string{"hosted"},
			}
			admin := f.scope(t, attemptProject, f.admin, true)
			if _, err := engine.Configure(t.Context(), admin, "configure-queue", configuration); err != nil {
				t.Fatal(err)
			}

			op := seedOperationListRow(t, f, 1, attemptProject, "held", "hosted", pull)
			const current = "review_attempt_00000000000000000000000000000001"
			const older = "review_attempt_00000000000000000000000000000002"
			attempt := func(id string) {
				t.Helper()
				admissionSQL(t, f, `INSERT INTO review_execution_attempts
(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id)
VALUES(?,?,?,'coderabbit','test-account','held',1,'{}','','')`, id, op, attemptProject)
			}
			attempt(current)
			admissionSQL(t, f, `UPDATE review_operations SET attempt_id=? WHERE id=?`, current, op)
			reservation := ""
			switch tc.reservation {
			case "older":
				attempt(older)
				reservation = older
			case "current":
				reservation = current
			}
			if reservation != "" {
				admissionSQL(t, f, `INSERT INTO review_execution_reservations
(provider,repository_id,pull_number,action_class,account,attempt_id)
VALUES('coderabbit',801,2,'hosted','test-account',?)`, reservation)
			}
			before := projectionDigest(t, f, "")
			beforeReservations := attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`)

			_, err = engine.ChangeQueue(t.Context(), f.scope(t, attemptProject, f.writer, false),
				"remove-held", "remove", QueueChange{
					ExpectedConfigurationRevision: 1, PullNumber: pull, Reason: "defunct",
				})
			if tc.protected {
				var failure *core.Error
				if !errors.As(err, &failure) || failure.Code != "review_queue_operation_pending" ||
					failure.Status != 409 {
					t.Fatalf("wanted pending-operation conflict, got %v", err)
				}
				if details, ok := failure.Details.(map[string]string); !ok || details["operation_id"] != op {
					t.Fatalf("wanted exact pending-operation conflict for %s, got %v", op, err)
				}
				if after := projectionDigest(t, f, ""); after != before {
					t.Fatal("refused retirement changed the queue projection")
				}
				if n := attemptCount(t, f.store, `SELECT count(*) FROM review_execution_config`); n != 1 {
					t.Fatalf("refused retirement changed configuration history: %d revisions", n)
				}
			} else {
				if err != nil {
					t.Fatalf("held operation without a current reservation should not block retirement: %v", err)
				}
				tx, err := f.store.DB().BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				config, revision, err := readConfiguration(t.Context(), tx, attemptProject)
				if err != nil || revision != 2 || len(config.Queue) != 0 {
					t.Fatalf("PR %d was not removed from Execution: rev=%d queue=%v err=%v", pull, revision, config.Queue, err)
				}
				var reason string
				if err := tx.QueryRowContext(t.Context(), `SELECT r.reason
 FROM review_workspace w JOIN review_retired_pulls r USING(project_id,snapshot_id)
 WHERE w.project_id=? AND r.number=?`, attemptProject, pull).Scan(&reason); err != nil || reason != "defunct" {
					t.Fatalf("PR %d was not retired in current Delivery: reason=%q err=%v", pull, reason, err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			var state, activeAttempt, attemptState string
			if err := f.store.DB().QueryRow(`SELECT o.state,o.attempt_id,a.state
FROM review_operations o JOIN review_execution_attempts a ON a.id=o.attempt_id
WHERE o.id=?`, op).Scan(&state, &activeAttempt, &attemptState); err != nil ||
				state != "held" || activeAttempt != current || attemptState != "held" {
				t.Fatalf("queue removal changed execution: operation=%s current=%s attempt=%s err=%v",
					state, activeAttempt, attemptState, err)
			}
			if n := attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`); n != beforeReservations {
				t.Fatal("queue removal released a reservation")
			}
			if reservation != "" {
				var retained string
				if err := f.store.DB().QueryRow(`SELECT attempt_id FROM review_execution_reservations`).Scan(&retained); err != nil || retained != reservation {
					t.Fatalf("queue removal changed the retained reservation: %q %v", retained, err)
				}
			}
		})
	}
}
