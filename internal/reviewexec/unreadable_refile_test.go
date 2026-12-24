package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

const refiledSubject = "review_record_unreadable/" + attemptProject + "/2"

// reportedPull is what a backup sees once the damage of this PR is reported.
func reportedPull(ctx context.Context) context.Context {
	return context.WithValue(ctx, reportedUnreadableKey{}, map[UnreadableReview]bool{{ProjectID: attemptProject, PullNumber: 2}: true})
}

// refiled runs the pass that finds the damage and returns the replacement.
func refiled(t *testing.T, f *attemptFixture, old string) (Operation, IntentLineage) {
	t.Helper()
	faults := (&turnFixture{attemptFixture: f}).recordFaults()
	if a, err := f.e.StartAttempt(t.Context(), attemptProject, old); err == nil || a.ID != "" {
		t.Fatal("a request with a damaged record started", a, err)
	}
	f.e.noteUnreadableOperation(t.Context(), f.store.DB(), attemptProject, old, waitUnavailable())
	f.e.reportUnreadable(t.Context())
	if len(faults) != 1 || !strings.Contains(faults[refiledSubject], "withdrew that request, which was never sent, and filed it again") {
		t.Fatal("the issue does not say what was done", faults)
	}
	before := cliWaitRead(t, f, old)
	if before.State != "cancelled" || before.Reason != unreadableWithdrawnReason {
		t.Fatal("the damaged request was not withdrawn", before)
	}
	var id string
	if err := f.store.DB().QueryRow(`SELECT successor_operation_id FROM review_intent_rebindings WHERE predecessor_operation_id=?`, old).Scan(&id); err != nil {
		t.Fatal(err)
	}
	next := cliWaitRead(t, f, id)
	lineage, err := readIntentLineage(t.Context(), f.store.DB(), attemptProject, id)
	if err != nil || next.State != "queued" || next.HeadSHA != before.HeadSHA || next.ActorID != before.ActorID || next.WorkerID != before.WorkerID || next.Channel != before.Channel {
		t.Fatal("the replacement is not the same request", before, next, err)
	}
	if err = f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		ctx = reportedPull(ctx)
		if err := ValidateIntentRebindingSnapshot(ctx, tx); err != nil {
			return err
		}
		return ValidateOperationWaitsSnapshot(ctx, tx)
	}); err != nil {
		t.Fatal("a backup would refuse the withdrawn request", err)
	}
	// The withdrawn request stays silent, and is not filed a second time.
	f.e.noteUnreadableOperation(t.Context(), f.store.DB(), attemptProject, old, waitUnavailable())
	if again, err := f.e.refileUnreadable(t.Context(), attemptProject, old); err != nil || again.successor != "" || len(f.e.unreadablePending) != 0 {
		t.Fatal("the withdrawn request was handled again", again, err)
	}
	return next, *lineage
}

// withdrawnAndFiledAgain returns the request that replaced a damaged one.
func withdrawnAndFiledAgain(t *testing.T, f *attemptFixture, old string) string {
	t.Helper()
	var state, reason, next string
	if err := f.store.DB().QueryRow(`SELECT o.state,o.reason,b.successor_operation_id FROM review_operations o JOIN review_intent_rebindings b ON b.predecessor_operation_id=o.id WHERE o.id=?`, old).Scan(&state, &reason, &next); err != nil || state != "cancelled" || reason != unreadableWithdrawnReason {
		t.Fatal("the damaged request was not withdrawn and filed again", state, reason, err)
	}
	return next
}

func refusedRefile(t *testing.T, f *attemptFixture, old string) {
	t.Helper()
	if got, err := f.e.refileUnreadable(t.Context(), attemptProject, old); got.successor != "" {
		t.Fatal("filed again", got, err)
	}
	var state string
	if err := f.store.DB().QueryRow(`SELECT state FROM review_operations WHERE id=?`, old).Scan(&state); err != nil || state != "queued" {
		t.Fatal("the held request changed", state, err)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE intent_predecessor_id=?`, old) != 0 {
		t.Fatal("a refused replacement was left behind")
	}
}

// about allows for a fixture clock that was set just before the last write.
func about(got, want time.Duration) bool { return got >= want && got < want+5*time.Second }

func floorIn(t *testing.T, v IntentLineage, now time.Time, wait time.Duration) {
	t.Helper()
	if due, ok := attemptRecordedTime(v.NotBefore); !ok || !about(due.Sub(now), wait) {
		t.Fatal("wrong wait before asking again", v.NotBefore, now, wait)
	}
}

func TestLostCLIWaitIsFiledAgain(t *testing.T) {
	f, a, _, now := cliWaitFixture(t)
	if _, err := f.e.ScheduleCLICooldown(t.Context(), attemptProject, a.ID, a.Revision); err != nil {
		t.Fatal(err)
	}
	admissionSQL(t, f, `UPDATE review_operation_waits SET retry_not_before='lost' WHERE operation_id=?`, a.OperationID)
	next, lineage := refiled(t, f, a.OperationID)
	floorIn(t, lineage, *now, 10*time.Minute)
	if lineage.CLIExhaustions != 1 {
		t.Fatal("the used-up answers were forgotten", lineage)
	}
	if early, err := f.e.StartAttempt(t.Context(), attemptProject, next.ID); err != nil || early.ID != "" {
		t.Fatal("asked again before the wait ended", early, err)
	}
	*now = now.Add(11 * time.Minute)
	if b, err := f.e.StartAttempt(t.Context(), attemptProject, next.ID); err != nil || b.ID == "" {
		t.Fatal("did not ask again after the wait", b, err)
	}
	if roundRead(t, f, 2, "cli").Used != 0 {
		t.Fatal("filing again spent a round")
	}
}

func TestLostHostedWaitHoldsTheProjectForAnHour(t *testing.T) {
	f, a, _, now := queuedCooldown(t)
	admissionSQL(t, f, `UPDATE review_operation_waits SET retry_not_before='lost' WHERE operation_id=?`, a.OperationID)
	next, lineage := refiled(t, f, a.OperationID)
	floorIn(t, lineage, *now, time.Hour)
	until, err := hostedSharedCooldownUntil(t.Context(), f.store.DB(), attemptProject, a.Provider, a.Account, *now)
	if err != nil || !about(until.Sub(*now), time.Hour) {
		t.Fatal("other PRs of the project do not wait", until, err)
	}
	other, err := hostedSharedCooldownUntil(t.Context(), f.store.DB(), otherAttemptProject, a.Provider, a.Account, *now)
	if err != nil || !other.IsZero() {
		t.Fatal("another project waits too", other, err)
	}
	if early, err := f.e.StartAttempt(t.Context(), attemptProject, next.ID); err != nil || early.ID != "" {
		t.Fatal("asked again before the wait ended", early, err)
	}
	*now = now.Add(61 * time.Minute)
	if until, err = hostedSharedCooldownUntil(t.Context(), f.store.DB(), attemptProject, a.Provider, a.Account, *now); err != nil || !until.IsZero() {
		t.Fatal("the project still waits", until, err)
	}
	if b, err := f.e.StartAttempt(t.Context(), attemptProject, next.ID); err != nil || b.ID == "" {
		t.Fatal("did not ask again after the wait", b, err)
	}
}

func TestDamagedQueueHistoryIsFiledAgainAgainstTodaysQueue(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2, 4)
		old := f.ask(t, 2)
		f.configureQueue(t, 1, 4, 2)
		admissionSQL(t, f.attemptFixture, `UPDATE review_execution_config SET body_json='{}' WHERE project_id=? AND revision=1`, attemptProject)
		next, lineage := refiled(t, f.attemptFixture, old.ID)
		if lineage.NotBefore != "" || next.ConfigurationRevision != 2 {
			t.Fatal("not filed against today's queue", next, lineage)
		}
	})
}

func TestRefiledRequestKeepsAPause(t *testing.T) {
	f, a, _, _ := cliWaitFixture(t)
	if _, err := f.e.ScheduleCLICooldown(t.Context(), attemptProject, a.ID, a.Revision); err != nil {
		t.Fatal(err)
	}
	admissionSQL(t, f, `UPDATE review_operation_waits SET retry_not_before='lost',paused=1 WHERE operation_id=?`, a.OperationID)
	if next, _ := refiled(t, f, a.OperationID); next.Wait == nil || !next.Wait.Paused {
		t.Fatal("a paused request came back unpaused", next.Wait)
	}
}

func TestRequestThatMayHaveBeenSentIsNotFiledAgain(t *testing.T) {
	for name, damage := range map[string]string{
		"external": `UPDATE review_execution_transitions SET external_id='sent' WHERE attempt_id=? AND revision=1`,
		"posting":  `UPDATE review_execution_transitions SET state='posting' WHERE attempt_id=? AND revision=1`,
		"history":  `DELETE FROM review_execution_transitions WHERE attempt_id=?`,
		"attempt":  `UPDATE review_execution_attempts SET external_id='sent' WHERE id=?`,
	} {
		t.Run(name, func(t *testing.T) {
			f, a, _, _ := cliWaitFixture(t)
			if _, err := f.e.ScheduleCLICooldown(t.Context(), attemptProject, a.ID, a.Revision); err != nil {
				t.Fatal(err)
			}
			admissionSQL(t, f, `UPDATE review_operation_waits SET retry_not_before='lost' WHERE operation_id=?`, a.OperationID)
			admissionSQL(t, f, damage, a.ID)
			refusedRefile(t, f, a.OperationID)
		})
	}
}

func TestReadableOrRefusedRequestIsNotFiledAgain(t *testing.T) {
	f := newTurnFixture(t, "cli", 2, 4)
	old := f.ask(t, 2)
	refusedRefile(t, f.attemptFixture, old.ID)
	// A pause that cannot be read holds the PR until a person settles it.
	admissionSQL(t, f.attemptFixture, `INSERT INTO review_pull_scheduling(project_id,pull_number,revision,paused,reason,actor_id,updated_at) VALUES(?,2,1,0,'','not an id!',?)`, attemptProject, stamp())
	refusedRefile(t, f.attemptFixture, old.ID)
}

func TestRefiledRequestKeepsItsAutomaticSelection(t *testing.T) {
	setup := func(t *testing.T) (*attemptFixture, Run, Operation, Operation) {
		f := schedulingFixture(t)
		schedulingCLIEnable(t, f, 0, true)
		schedulingCLIGenerate(t, f, true)
		selectionNext(t, f, &refreshTestReader{})
		run := schedulingLatest(t, f)
		root := cliWaitRead(t, f, run.OperationID)
		linked, err := f.e.rebindQueuedIntent(t.Context(), root, freshIntentSource(root))
		if err != nil {
			t.Fatal(err)
		}
		return f, run, root, linked
	}
	t.Run("damaged link", func(t *testing.T) {
		f, run, root, linked := setup(t)
		admissionSQL(t, f, `UPDATE review_intent_rebindings SET source_json='{}' WHERE successor_operation_id=?`, linked.ID)
		result, err := f.e.refileUnreadable(t.Context(), attemptProject, linked.ID)
		if err != nil || result.successor == "" {
			t.Fatal(result, err)
		}
		if err = f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			next, err := readOperation(ctx, tx, attemptProject, result.successor)
			if err != nil {
				return err
			}
			selection, err := automaticOperationSelection(ctx, tx, next)
			if err != nil {
				return err
			}
			if selection != run.ID {
				t.Fatal("lost the selection that asked for the review", selection)
			}
			// The request before the damaged one still reads.
			if _, err = readOperation(ctx, tx, attemptProject, root.ID); err != nil {
				return err
			}
			return ValidateIntentRebindingSnapshot(reportedPull(ctx), tx)
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("lost link", func(t *testing.T) {
		f, _, _, linked := setup(t)
		admissionSQL(t, f, `DELETE FROM review_intent_rebindings WHERE successor_operation_id=?`, linked.ID)
		refusedRefile(t, f, linked.ID)
	})
}
