package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestInterruptedUnqueriedHostedRetryPreservesIntent(t *testing.T) {
	f, original, in, now := queuedCooldown(t)
	scope := f.scope(t, attemptProject, f.writer, false)
	before := bindingOperation(t, f, scope, original.OperationID)
	*now = in.Observation.RetryNotBefore
	retry := f.start(t, attemptProject, Receipt{ID: original.OperationID})
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	after := bindingOperation(t, f, scope, original.OperationID)
	if after.State != "queued" || after.AttemptID != "" || !reflect.DeepEqual(after.Wait, before.Wait) {
		t.Fatalf("lost original retry: %+v", after)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_attempts WHERE id=? AND state='cancelled'`, retry.ID) != 1 {
		t.Fatal("interrupted attempt not terminal")
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=?`, retry.ID) != 0 {
		t.Fatal("reservation not released")
	}
	baseline, err := f.e.RetryBaseline(t.Context(), attemptProject, after.ID)
	if err != nil || baseline == nil || *baseline != in.Anchor {
		t.Fatal("lost baseline", baseline, err)
	}
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	stable := bindingOperation(t, f, scope, after.ID)
	if !reflect.DeepEqual(after, stable) {
		t.Fatal("repeat recovery mutated intent")
	}
	assertCLIWaitSnapshot(t, f)
	next := f.start(t, attemptProject, Receipt{ID: after.ID})
	if next.ID == retry.ID || next.OperationID != original.OperationID {
		t.Fatal("replacement identity", next)
	}
}

func TestInterruptedHostedRetryWithQueryDoesNotRequeue(t *testing.T) {
	f, original, in, now := queuedCooldown(t)
	*now = in.Observation.RetryNotBefore
	retry := f.start(t, attemptProject, Receipt{ID: original.OperationID})
	// A raw retained query row is enough to fence this recovery even if its
	// payload cannot be decoded. Never infer absence from malformed evidence.
	admissionSQL(t, f, `INSERT INTO review_hosted_allowance_queries SELECT 'review_query_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',project_id,?,operation_id,capability_fingerprint,revision,'{}' FROM review_hosted_allowance_queries WHERE attempt_id=?`, retry.ID, original.ID)
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	after := bindingOperation(t, f, f.scope(t, attemptProject, f.writer, false), original.OperationID)
	if after.State == "queued" {
		t.Fatal("query-bearing attempt requeued")
	}
}

func interruptedSnapshotsValid(t *testing.T, f *attemptFixture) {
	t.Helper()
	assertCLIWaitSnapshot(t, f)
	if err := ValidateAllowanceSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal("interrupted history fails the backup allowance check", err)
	}
}

func interruptedRequeued(t *testing.T, f *attemptFixture, before Operation, a Attempt) {
	t.Helper()
	after := cliWaitRead(t, f, before.ID)
	if after.State != "queued" || after.Reason != "" || after.AttemptID != "" || after.CreatedAt != before.CreatedAt || after.ActorID != before.ActorID || after.WorkerID != before.WorkerID || after.AllowOutOfOrder != before.AllowOutOfOrder || after.OverrideFileLimit != before.OverrideFileLimit {
		t.Fatal("interrupted request lost its identity or place", after)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_operations`) != 1 || attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`) != 0 {
		t.Fatal("interruption duplicated the request or kept its reservation")
	}
	assertInterruptedHistory(t, f, a)
}

func assertInterruptedHistory(t *testing.T, f *attemptFixture, a Attempt) {
	t.Helper()
	interruptedSnapshotsValid(t, f)
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		o, err := readOperationBase(ctx, tx, attemptProject, a.OperationID)
		if err != nil {
			return err
		}
		old, err := readAttempt(ctx, tx, attemptProject, a.ID)
		if err != nil {
			return err
		}
		if _, ok, err := historicalInterruptedOperation(ctx, tx, o, old); err != nil || !ok {
			t.Fatal("interrupted attempt has no readable history", ok, err)
		}
		return validateOperationWaitHistory(ctx, tx, o)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedPreparationReturnsDirectRequestUntilLimit(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			f := newAttemptFixture(t)
			f.configure(t, attemptProject, "test-capability", 0, false)
			r := f.enqueue(t, attemptProject, "interrupted-request", channel, 2, 1)
			before := cliWaitRead(t, f, r.ID)
			for range interruptedPreparationLimit {
				a := f.start(t, attemptProject, r)
				if err := f.e.RecoverInterrupted(t.Context()); err != nil {
					t.Fatal(err)
				}
				interruptedRequeued(t, f, before, a)
			}
			last := f.start(t, attemptProject, r)
			if err := f.e.RecoverInterrupted(t.Context()); err != nil {
				t.Fatal(err)
			}
			if after := cliWaitRead(t, f, r.ID); after.State != "cancelled" || after.Reason != supervisorInterruptedReason || after.AttemptID != last.ID {
				t.Fatal("repeated interruption did not stop at its limit", after)
			}
			interruptedSnapshotsValid(t, f)
		})
	}
}

func TestInterruptedHostedPreparationKeepsWatchingItsQuestion(t *testing.T) {
	f, a, q, _ := hostedAllowanceFixture(t)
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	settled := func() string {
		return snapshotTable(t, f, "review_operations") + snapshotTable(t, f, "review_execution_attempts") + snapshotTable(t, f, "review_hosted_reply_waits") + snapshotTable(t, f, "review_hosted_allowance_queries")
	}
	o := cliWaitRead(t, f, a.OperationID)
	if o.State != "held" || o.Reason != HostedReplyWaitReason || o.AttemptID != a.ID {
		t.Fatal("lost the outstanding question", o)
	}
	var state, deadline string
	if err := f.store.DB().QueryRow(`SELECT state,deadline_at FROM review_hosted_reply_waits WHERE operation_id=?`, o.ID).Scan(&state, &deadline); err != nil {
		t.Fatal(err)
	}
	if state != "waiting" || !replyWaitTime(deadline).Equal(q.Comment.CreatedAt.Add(hostedReplyFirstWait)) {
		t.Fatal("restart moved the question's deadline", state, deadline)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`) != 0 {
		t.Fatal("waiting question kept the lane reserved")
	}
	before := settled()
	if err := f.e.RecoverInterrupted(t.Context()); err != nil || before != settled() {
		t.Fatal("second restart changed the wait", err)
	}
	interruptedSnapshotsValid(t, f)
}

func TestInterruptedPreparationWithRetainedAllowanceRequeues(t *testing.T) {
	t.Run("late question", func(t *testing.T) {
		f, a, q, _ := hostedAllowanceFixture(t)
		before := cliWaitRead(t, f, a.OperationID)
		f.e.schedulingNow = func() time.Time { return q.Comment.CreatedAt.Add(hostedReplyFirstWait) }
		if err := f.e.RecoverInterrupted(t.Context()); err != nil {
			t.Fatal(err)
		}
		interruptedRequeued(t, f, before, a)
		if attemptCount(t, f.store, `SELECT count(*) FROM review_hosted_reply_waits`) != 0 {
			t.Fatal("an expired question was adopted")
		}
	})
	t.Run("exhausted reply chain", func(t *testing.T) {
		f, a, _, _ := hostedAllowanceFixture(t)
		before := cliWaitRead(t, f, a.OperationID)
		// The parent row only places this request in its replacement chain.
		conn, err := f.store.DB().Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), `PRAGMA foreign_keys=OFF`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), `INSERT INTO review_hosted_reply_waits(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,outcome,updated_at,replacement_operation_id) VALUES('review_operation_parent',?,'review_attempt_parent',2,?,?,?,'replied',1,?,?,'',?,?)`,
			attemptProject, before.HeadSHA, before.CapabilityFingerprint, hostedReplyWaitGenerations-1, stamp(), stamp(), stamp(), a.OperationID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), `PRAGMA foreign_keys=ON`); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		if err := f.e.RecoverInterrupted(t.Context()); err != nil {
			t.Fatal(err)
		}
		interruptedRequeued(t, f, before, a)
	})
	t.Run("unconfirmed question", func(t *testing.T) {
		f, a, anchor, poster, provider := hostedQueryFixture(t)
		before := cliWaitRead(t, f, a.OperationID)
		if _, _, err := f.e.BeginHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, anchor, poster, provider); err != nil {
			t.Fatal(err)
		}
		if err := f.e.RecoverInterrupted(t.Context()); err != nil {
			t.Fatal(err)
		}
		interruptedRequeued(t, f, before, a)
	})
	t.Run("hosted answer", func(t *testing.T) {
		f, a, _, in := hostedAllowanceFixture(t)
		before := cliWaitRead(t, f, a.OperationID)
		if err := f.e.RecordHostedAllowance(t.Context(), attemptProject, a.ID, 1, in); err != nil {
			t.Fatal(err)
		}
		if err := f.e.RecoverInterrupted(t.Context()); err != nil {
			t.Fatal(err)
		}
		interruptedRequeued(t, f, before, a)
	})
	t.Run("cli answer", func(t *testing.T) {
		f, a, in := cliAllowanceFixture(t)
		before := cliWaitRead(t, f, a.OperationID)
		if err := f.e.RecordCLIAllowance(t.Context(), attemptProject, a.ID, 1, in); err != nil {
			t.Fatal(err)
		}
		if err := f.e.RecoverInterrupted(t.Context()); err != nil {
			t.Fatal(err)
		}
		interruptedRequeued(t, f, before, a)
	})
}

func TestInterruptedPreparationCanFollowChangedBase(t *testing.T) {
	f := supervisorFixture(t)
	r := f.enqueue(t, attemptProject, "interrupted-then-moved", "cli", 2, 1)
	f.start(t, attemptProject, r)
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	retry := f.start(t, attemptProject, r)
	old := cliWaitRead(t, f, r.ID)
	next, err := f.e.replacePreparingIntent(t.Context(), old, retry, freshIntentBaseSource(old))
	if err != nil || next.State != "queued" {
		t.Fatal("an unused interrupted attempt blocked the new base", next, err)
	}
	interruptedSnapshotsValid(t, f)
	// The limit follows the request into its new source generation.
	for range interruptedPreparationLimit - 1 {
		f.start(t, attemptProject, Receipt{ID: next.ID})
		if err := f.e.RecoverInterrupted(t.Context()); err != nil {
			t.Fatal(err)
		}
		if o := cliWaitRead(t, f, next.ID); o.State != "queued" {
			t.Fatal("stopped before the limit", o)
		}
	}
	f.start(t, attemptProject, Receipt{ID: next.ID})
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	if o := cliWaitRead(t, f, next.ID); o.State != "cancelled" {
		t.Fatal("a new base reset the interruption limit", o)
	}
}

func TestStoppedPreparationIsSentOnceAfterRestart(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		for _, point := range []string{"preparation_failed", "prepared"} {
			t.Run(channel+"/"+point, func(t *testing.T) {
				f := supervisorFixture(t)
				r := f.enqueue(t, attemptProject, "stopped-preparation", channel, 2, 1)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				first := &controlledDriver{prepare: func(_ context.Context, o Operation, _ Configuration, a Attempt) (Preparation, error) {
					stop()
					if point == "preparation_failed" {
						return Preparation{}, context.Canceled
					}
					return Preparation{Anchor: attemptAnchor(o.ProjectID, o.PullNumber), Intent: "synthetic-intent-" + a.ID}, nil
				}}
				done, err := f.e.Start(ctx, map[string]Driver{"test-capability": first, "other-account": first})
				if err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil || first.calls.Load() != 0 {
					t.Fatal("stop failed or sent a review", err)
				}
				if o := cliWaitRead(t, f, r.ID); o.State != "preparing" {
					t.Fatal("stop decided the request's outcome", o)
				}
				restarted, cancel := context.WithCancel(t.Context())
				defer cancel()
				second := &controlledDriver{dispatch: func(_ context.Context, o Operation, _ Attempt, _ func(context.Context, string) error) (Result, error) {
					if o.Channel == "hosted" {
						return Result{State: "completed", Reason: "synthetic_capture", ExternalID: "77"}, nil
					}
					return Result{State: "completed", Reason: "synthetic_capture"}, nil
				}}
				done, err = f.e.Start(restarted, map[string]Driver{"test-capability": second, "other-account": second})
				if err != nil {
					t.Fatal(err)
				}
				waitSupervisor(t, "restarted request did not complete", func() bool { return cliWaitRead(t, f, r.ID).State == "completed" })
				cancel()
				if err := <-done; err != nil || second.calls.Load() != 1 {
					t.Fatal("restarted request was not sent exactly once", second.calls.Load(), err)
				}
				interruptedSnapshotsValid(t, f)
			})
		}
	}
}

func TestOverloadedPreparationWriteDoesNotStopSupervisor(t *testing.T) {
	previous := interruptedPreparationBackoff
	interruptedPreparationBackoff = time.Millisecond
	t.Cleanup(func() { interruptedPreparationBackoff = previous })
	f := supervisorFixture(t)
	r := f.enqueue(t, attemptProject, "overloaded-preparation", "cli", 2, 1)
	before := cliWaitRead(t, f, r.ID)
	a := f.start(t, attemptProject, r)
	fatal := errors.New("original failure")
	if err := f.e.releaseOverloadedPreparation(t.Context(), a, core.Fail("storage_unavailable", "damaged", 500), fatal); err != fatal {
		t.Fatal("a genuine storage fault was hidden", err)
	}
	if o := cliWaitRead(t, f, r.ID); o.State != "preparing" {
		t.Fatal("a fatal failure settled the attempt", o)
	}
	if err := f.e.releaseOverloadedPreparation(t.Context(), a, core.Fail("overloaded", "busy", 503), fatal); err != nil {
		t.Fatal(err)
	}
	interruptedRequeued(t, f, before, a)
	// An admission that did commit, but never launched, returns too.
	a = f.start(t, attemptProject, r)
	if _, err := f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, attemptAnchor(attemptProject, 2), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.e.releaseOverloadedPreparation(t.Context(), a, core.Fail("overloaded", "busy", 503), fatal); err != nil {
		t.Fatal(err)
	}
	interruptedRequeued(t, f, before, a)
	// One that may have been sent never does.
	a = admitForLaunch(t, f, r, "cli")
	markLaunched(t, f.e, a)
	if err := f.e.releaseOverloadedPreparation(t.Context(), a, core.Fail("overloaded", "busy", 503), fatal); err != fatal {
		t.Fatal("a possibly sent attempt was treated as unused", err)
	}
	if o := cliWaitRead(t, f, r.ID); o.State != "active" || o.AttemptID != a.ID {
		t.Fatal("an admitted attempt changed", o)
	}
}

func TestOverloadedOutcomeWriteKeepsTheKnownResult(t *testing.T) {
	previous := interruptedPreparationBackoff
	interruptedPreparationBackoff = time.Millisecond
	t.Cleanup(func() { interruptedPreparationBackoff = previous })
	f := supervisorFixture(t)
	r := f.enqueue(t, attemptProject, "overloaded-outcome", "cli", 2, 1)
	refusals := 0
	f.e.publishAttempt = func(_ context.Context, _ *sql.Tx, a Attempt) error {
		if a.State == "completed" && refusals < 5 {
			refusals++
			return core.Fail("overloaded", "busy", 503)
		}
		return nil
	}
	driver := &controlledDriver{}
	if err := f.e.processNext(t.Context(), map[string]Driver{"test-capability": driver, "other-account": driver}); err != nil {
		t.Fatal("overload stopped the supervisor", err)
	}
	if o := cliWaitRead(t, f, r.ID); o.State != "completed" || refusals != 5 || driver.calls.Load() != 1 {
		t.Fatal("the known result was lost or the review repeated", o, refusals, driver.calls.Load())
	}
}
