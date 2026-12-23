package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// confirmHostedRunning marks attemptID as triggered with external ID trigger
// and, when started, retains CodeRabbit's check run as activity evidence.
func confirmHostedRunning(t *testing.T, f *attemptFixture, operationID, trigger string, started bool) {
	t.Helper()
	db := f.store.DB()
	var attemptID string
	if err := db.QueryRow(`SELECT attempt_id FROM review_operations WHERE id=?`, operationID).Scan(&attemptID); err != nil {
		t.Fatal(err)
	}
	if attemptID == "" {
		attemptID = "review_attempt_confirmed_" + trigger
		if _, err := db.Exec(`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id) SELECT ?,id,project_id,'coderabbit','test-account','active',3,'null','',? FROM review_operations WHERE id=?`, attemptID, trigger, operationID); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`UPDATE review_operations SET state='active',attempt_id=?,updated_at=? WHERE id=?`, attemptID, at, operationID); err != nil {
		t.Fatal(err)
	}
	if started {
		body := `{"attempt_id":"` + attemptID + `","kind":"hosted_check_observed","trigger_id":"` + trigger + `","check_run_id":1}`
		if _, err := db.Exec(`INSERT INTO review_activity_evidence(attempt_id,project_id,body_json) SELECT ?,project_id,? FROM review_operations WHERE id=?`, attemptID, body, operationID); err != nil {
			t.Fatal(err)
		}
	}
}

// Hosted dispatch stays strictly serial until CodeRabbit has visibly started
// the front PR's review, so the front PR gets the slot on a one-per-hour
// plan; once it is confirmed running, the next PR may start (Ben, 12 Dec 2026).
func TestHostedLaneStaysSerialUntilFrontRunIsConfirmed(t *testing.T) {
	for _, started := range []bool{false, true} {
		f := schedulingFixtureWithQueue(t, []int64{2, 4})
		schedulingEnable(t, f, 0, true)
		schedulingGenerate(t, f, true)
		selectionNext(t, f, &refreshTestReader{})
		first := schedulingLatest(t, f)
		var pull int64
		if err := f.store.DB().QueryRow(`SELECT pull_number FROM review_operations WHERE id=?`, first.OperationID).Scan(&pull); err != nil || pull != 2 {
			t.Fatal("front PR did not get the first Hosted slot", pull, err)
		}
		confirmHostedRunning(t, f, first.OperationID, "101", started)
		schedulingGenerate(t, f, started)
		if started {
			selectionNext(t, f, &refreshTestReader{})
			var pulls int
			if err := f.store.DB().QueryRow(`SELECT count(DISTINCT pull_number) FROM review_operations WHERE channel='hosted'`).Scan(&pulls); err != nil || pulls != 2 {
				t.Fatal("lane did not move on past the confirmed running PR", pulls, err)
			}
		}
	}
}

// A stated CodeRabbit cooldown on one PR holds every PR of the project until
// it ends: the limit is the account's, so asking on other PRs only wastes
// query comments (FireMUD 11 Dec 2026).
func TestHostedCooldownHoldsTheWholeLane(t *testing.T) {
	for _, ended := range []bool{false, true} {
		f := schedulingFixtureWithQueue(t, []int64{2, 4})
		schedulingEnable(t, f, 0, true)
		schedulingGenerate(t, f, true)
		selectionNext(t, f, &refreshTestReader{})
		first := schedulingLatest(t, f)
		attempt := "review_attempt_cooldown_baseline"
		if _, err := f.store.DB().Exec(`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id) SELECT ?,id,project_id,'coderabbit','test-account','held',2,'null','','' FROM review_operations WHERE id=?`, attempt, first.OperationID); err != nil {
			t.Fatal(err)
		}
		due := time.Now().UTC().Add(50 * time.Minute)
		if ended {
			due = time.Now().UTC().Add(-time.Minute)
		}
		if _, err := f.store.DB().Exec(`INSERT INTO review_operation_waits(operation_id,baseline_attempt_id,retry_not_before,paused) VALUES(?,?,?,0)`, first.OperationID, attempt, due.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().Exec(`UPDATE review_operations SET state='queued',attempt_id='' WHERE id=?`, first.OperationID); err != nil {
			t.Fatal(err)
		}
		schedulingGenerate(t, f, ended)
	}
}

// chatLimitElsewhere records that another project on the same account met
// CodeRabbit's chat limit.
func chatLimitElsewhere(t *testing.T, f *attemptFixture, due time.Time) {
	t.Helper()
	f.configure(t, otherAttemptProject, "test-capability", 0, false)
	other := f.enqueue(t, otherAttemptProject, "chat-limit-elsewhere", "hosted", 2, 1)
	if _, err := f.store.DB().Exec(`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id) VALUES('review_attempt_chat_limit',?,?,'coderabbit','test-account','held',2,'null','','')`, other.ID, otherAttemptProject); err != nil {
		t.Fatal(err)
	}
	body := `{"input":{"observation":{"State":"cooldown_observed","Reason":"` + reviewprovider.HostedChatCooldownReason + `","RetryNotBefore":"` + due.UTC().Format(time.RFC3339Nano) + `"}}}`
	if _, err := f.store.DB().Exec(`INSERT INTO review_hosted_preflight(attempt_id,project_id,body_json) VALUES('review_attempt_chat_limit',?,?)`, otherAttemptProject, body); err != nil {
		t.Fatal(err)
	}
}

// CodeRabbit's chat limit is the account's: while a chat cooldown met in any
// project is live, no Hosted request on the account starts. A review it stopped
// with nothing posted, automatic or asked for, before its first question or in
// the last check before posting, goes back to its place in the queue and starts
// by itself afterwards (12 Dec 2026, FireMUD #3461; 23 Dec 2026).
func TestHostedChatCooldownHoldsTheLaneThenRetriesTheStoppedFront(t *testing.T) {
	for _, automatic := range []bool{true, false} {
		for _, lastStep := range []bool{false, true} {
			t.Run(fmt.Sprintf("automatic=%t/last step=%t", automatic, lastStep), func(t *testing.T) {
				f := schedulingFixtureWithQueue(t, []int64{2, 4})
				f.e.publishAttempt = publishAttemptTransition
				var id string
				if automatic {
					schedulingEnable(t, f, 0, true)
					schedulingGenerate(t, f, true)
					selectionNext(t, f, &refreshTestReader{})
					id = schedulingLatest(t, f).OperationID
				} else {
					id = f.enqueue(t, attemptProject, "asked-for", "hosted", 2, 1).ID
				}
				front := cliWaitRead(t, f, id)
				a := f.start(t, attemptProject, Receipt{ID: id})
				state := "held"
				if lastStep {
					var err error
					if a, err = f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, attemptAnchor(attemptProject, 2), "review intent"); err != nil {
						t.Fatal(err)
					}
					state = "failed"
				}
				due := time.Now().Add(40 * time.Minute)
				chatLimitElsewhere(t, f, due)
				stopped, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, state, hostedChatGateHold, "")
				if err != nil {
					t.Fatal(err)
				}
				waiting := cliWaitRead(t, f, id)
				if waiting.State != "queued" || waiting.Reason != "" || waiting.AttemptID != "" || waiting.CreatedAt != front.CreatedAt {
					t.Fatal("the stopped review did not go back to the queue", waiting)
				}
				if stopped.State != state || attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id='`+a.ID+`'`) != 0 {
					t.Fatal("the stopped attempt kept the slot", stopped)
				}
				now := due.Add(-time.Second)
				f.e.schedulingNow = func() time.Time { return now }
				if automatic {
					schedulingGenerate(t, f, false)
				}
				priorityPending(t, f)
				if a, err := f.e.StartAttempt(t.Context(), attemptProject, id); err != nil || a.ID != "" {
					t.Fatal("started during the chat cooldown", a, err)
				}
				scope := f.scope(t, attemptProject, f.writer, false)
				if cause := f.e.queuedDiagnostic(t.Context(), scope, id, waiting.Revision); cause != "hosted_prior_cooldown" {
					t.Fatal("the waiting request did not name the cooldown", cause)
				}
				for _, validate := range []func(context.Context, *sql.Tx) error{ValidateOperationWaitsSnapshot, func(ctx context.Context, tx *sql.Tx) error {
					o, err := readOperationBase(ctx, tx, attemptProject, id)
					if err != nil {
						return err
					}
					return validateOperationWaitHistory(ctx, tx, o)
				}} {
					if err := f.e.readAdmission(t.Context(), validate); err != nil {
						t.Fatal("the stopped attempt failed backup validation", err)
					}
				}

				now = due.Add(time.Second)
				if ready, err := f.e.pending(t.Context()); err != nil || !slices.ContainsFunc(ready, func(o Operation) bool { return o.ID == id }) {
					t.Fatal("the request did not become ready again", ready, err)
				}
				next := f.start(t, attemptProject, Receipt{ID: id})
				if next.ID == a.ID {
					t.Fatal("the stopped attempt was reused")
				}
			})
		}
	}
}

// A review whose own question met the limit has something on the pull request;
// it waits on the stated deadline instead of going straight back to the queue.
// A stop with a posted review is never put back either.
func TestHostedChatCooldownNeverRequeuesAskedOrPostedWork(t *testing.T) {
	f, a, in := cooldownObservationFixture(t)
	in.Observation.Reason = reviewprovider.HostedChatCooldownReason
	if err := f.e.RecordHostedCooldown(t.Context(), attemptProject, a.ID, 1, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", hostedChatGateHold, ""); err != nil {
		t.Fatal(err)
	}
	if o := cliWaitRead(t, f, a.OperationID); o.State != "held" || o.AttemptID != a.ID {
		t.Fatal(o)
	}
	f, a, _ = hostedActionFixture(t)
	if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "failed", hostedChatGateHold, "91"); err != nil {
		t.Fatal(err)
	}
	if o := cliWaitRead(t, f, a.OperationID); o.State != "failed" || o.AttemptID != a.ID {
		t.Fatal(o)
	}
}

// FireMUD #3461 (12 Dec 2026): the PR moved while its automatic request sat
// stopped on a hold that retries. The retry only fires for the head it names, so
// the stop is closed as target_superseded when the PR read shows the move.
// A rebound request (FireController #143, 12 Dec 2026) keeps its root's
// automatic selection, which backup validation must follow once retired.
func TestRetryingStopOnMovedHeadIsRetired(t *testing.T) {
	for _, rebound := range []bool{false, true} {
		t.Run(fmt.Sprint("rebound=", rebound), func(t *testing.T) { testRetryingStopRetired(t, rebound) })
	}
}

func testRetryingStopRetired(t *testing.T, rebound bool) {
	f := schedulingFixtureWithQueue(t, []int64{2})
	schedulingEnable(t, f, 0, true)
	schedulingGenerate(t, f, true)
	selectionNext(t, f, &refreshTestReader{})
	front := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
	if rebound {
		next, err := f.e.rebindQueuedIntent(t.Context(), front, freshIntentSource(front))
		if err != nil {
			t.Fatal(err)
		}
		front = next
	}
	holdAutomaticCLISource(t, f, front, overloadedHostedAllowanceHold)
	stopped := cliWaitRead(t, f, front.ID)
	retire := func(head string) int {
		var n int
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			n, err = f.e.retireMovedAutomatic(ctx, tx, attemptProject, 2, head, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if retire(stopped.HeadSHA) != 0 || cliWaitRead(t, f, front.ID).State != "held" {
		t.Fatal("a stop on the current head was retired")
	}
	if retire(strings.Repeat("e", 40)) != 1 {
		t.Fatal("stop on the old head was not retired")
	}
	closed := cliWaitRead(t, f, front.ID)
	if closed.State != "cancelled" || closed.Reason != "target_superseded" || closed.Revision != stopped.Revision+2 {
		t.Fatal(closed)
	}
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return ValidateOperationWaitsSnapshot(ctx, tx)
	}); err != nil {
		t.Fatal("retired stop failed backup validation", err)
	}
}

// A release before 23 Dec 2026 left an automatic request stopped by the chat
// limit held and retried it later. Startup puts such a stop back in the queue,
// so it keeps its turn, and leaves one that got further than that alone.
func TestStartupRequeuesEarlierChatStops(t *testing.T) {
	for _, used := range []bool{false, true} {
		t.Run(fmt.Sprint("used=", used), func(t *testing.T) {
			f := schedulingFixtureWithQueue(t, []int64{2, 4})
			f.e.publishAttempt = publishAttemptTransition
			schedulingEnable(t, f, 0, true)
			schedulingGenerate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			id := schedulingLatest(t, f).OperationID
			a := f.start(t, attemptProject, Receipt{ID: id})
			due := time.Now().Add(40 * time.Minute)
			chatLimitElsewhere(t, f, due)
			if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", hostedChatGateHold, ""); err != nil {
				t.Fatal(err)
			}
			// As the earlier release left it.
			admissionSQL(t, f, `UPDATE review_operations SET state='held',reason=?,attempt_id=? WHERE id=?`, hostedChatGateHold, a.ID, id)
			if used {
				admissionSQL(t, f, `UPDATE review_execution_attempts SET intent='review intent' WHERE id=?`, a.ID)
			}
			held := cliWaitRead(t, f, id)
			for range 2 {
				if err := f.e.RecoverInterrupted(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			got := cliWaitRead(t, f, id)
			if used {
				if got.State != "held" || got.Revision != held.Revision {
					t.Fatal("a stop that got further was put back", got)
				}
				return
			}
			if got.State != "queued" || got.AttemptID != "" || got.Reason != "" || got.Revision != held.Revision+1 || got.CreatedAt != held.CreatedAt {
				t.Fatal("the earlier stop was not put back once", got)
			}
			if err := f.store.BackgroundRead(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				return ValidateOperationWaitsSnapshot(ctx, tx)
			}); err != nil {
				t.Fatal("backup validation refuses it", err)
			}
			now := due.Add(-time.Second)
			f.e.schedulingNow = func() time.Time { return now }
			if a, err := f.e.StartAttempt(t.Context(), attemptProject, id); err != nil || a.ID != "" {
				t.Fatal("started during the chat limit", a, err)
			}
			now = due.Add(time.Second)
			if a, err := f.e.StartAttempt(t.Context(), attemptProject, id); err != nil || a.ID == "" {
				t.Fatal("did not start after the chat limit", err)
			}
		})
	}
}
