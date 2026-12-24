package reviewexec

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"
)

func TestAutomaticStoppedPreparationRetryBothChannels(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			f := schedulingFixtureWithQueue(t, []int64{2})
			enable, generate := schedulingEnable, schedulingGenerate
			if channel == "cli" {
				enable, generate = schedulingCLIEnable, schedulingCLIGenerate
			}
			enable(t, f, 0, true)
			generate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			run := schedulingLatest(t, f)
			o := cliWaitRead(t, f, run.OperationID)
			a := f.start(t, attemptProject, Receipt{ID: o.ID})
			stopped, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "cancelled", "supervisor_stopping", "")
			if err != nil {
				t.Fatal(err)
			}
			terminal := cliWaitRead(t, f, o.ID)
			at, _ := attemptRecordedTime(terminal.UpdatedAt)
			now := at.Add(transientSourceDelay - time.Nanosecond)
			f.e.schedulingNow = func() time.Time { return now }
			generate(t, f, false)
			now = at.Add(transientSourceDelay)
			generate(t, f, true)
			next := cliWaitRead(t, f, o.ID)
			if next.State != "queued" || next.AttemptID != "" || next.CreatedAt != o.CreatedAt || next.Revision != terminal.Revision+1 {
				t.Fatal(next)
			}
			if attemptCount(t, f.store, "SELECT count(*) FROM review_operations") != 1 || attemptCount(t, f.store, "SELECT count(*) FROM review_execution_attempts") != 1 {
				t.Fatal("duplicated operation or attempt")
			}
			old, err := readAttempt(t.Context(), f.store.DB(), attemptProject, a.ID)
			if err != nil || !reflect.DeepEqual(old, stopped) {
				t.Fatal("history changed", err)
			}
			if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error { return ValidateOperationWaitsSnapshot(ctx, tx) }); err != nil {
				t.Fatal("backup history invalid", err)
			}
			assertDetachedPreparationHistory(t, f, next, stopped)
			second := f.start(t, attemptProject, Receipt{ID: o.ID})
			if _, err = f.e.Advance(t.Context(), attemptProject, second.ID, second.Revision, "cancelled", "supervisor_stopping", ""); err != nil {
				t.Fatal(err)
			}
			// Stopped twice: the request itself is not reused again, but the lane
			// gets a new one on the shared fault schedule.
			at, _ = attemptRecordedTime(cliWaitRead(t, f, o.ID).UpdatedAt)
			now = at.Add(unusedPreparationRetrySchedule[0] - time.Nanosecond)
			generate(t, f, false)
			now = at.Add(unusedPreparationRetrySchedule[0])
			generate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			if again := cliWaitRead(t, f, schedulingLatest(t, f).OperationID); again.ID == o.ID || again.State != "queued" || again.PullNumber != 2 {
				t.Fatal("twice-stopped preparation stranded its lane", again)
			}
		})
	}
}

// A restart that kills the server while a review is being prepared returns the
// same request to its queue. Its lane once sat on "Tried this commit" for good.
func TestAutomaticPreparationKilledByRestartIsReviewedAgain(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			f := schedulingFixtureWithQueue(t, []int64{2})
			enable, generate := schedulingLaneHelpers(channel)
			enable(t, f, 0, true)
			generate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
			for range interruptedPreparationLimit {
				a := f.start(t, attemptProject, Receipt{ID: o.ID})
				if err := f.e.RecoverInterrupted(t.Context()); err != nil {
					t.Fatal(err)
				}
				interruptedRequeued(t, f, o, a)
			}
			f.start(t, attemptProject, Receipt{ID: o.ID})
			if err := f.e.RecoverInterrupted(t.Context()); err != nil {
				t.Fatal(err)
			}
			// Past the limit the lane gets a new request on the fault schedule.
			stopped := cliWaitRead(t, f, o.ID)
			if stopped.State != "cancelled" || stopped.Reason != "supervisor_interrupted" {
				t.Fatal(stopped)
			}
			at, _ := attemptRecordedTime(stopped.UpdatedAt)
			now := at.Add(unusedPreparationRetrySchedule[0] - time.Nanosecond)
			f.e.schedulingNow = func() time.Time { return now }
			generate(t, f, false)
			now = at.Add(unusedPreparationRetrySchedule[0])
			generate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			if next := cliWaitRead(t, f, schedulingLatest(t, f).OperationID); next.ID == o.ID || next.State != "queued" || next.PullNumber != 2 {
				t.Fatal("killed preparation stranded its lane", next)
			}
		})
	}
}

func TestAutomaticStoppedPreparationDoesNotRetryOtherCancellation(t *testing.T) {
	for _, reason := range []string{"operator_verified_external_stop", "source_superseded"} {
		t.Run(reason, func(t *testing.T) {
			f := schedulingFixtureWithQueue(t, []int64{2})
			schedulingEnable(t, f, 0, true)
			schedulingGenerate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
			a := f.start(t, attemptProject, Receipt{ID: o.ID})
			if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "cancelled", reason, ""); err != nil {
				t.Fatal(err)
			}
			f.e.schedulingNow = func() time.Time { return time.Now().Add(time.Hour) }
			schedulingGenerate(t, f, false)
		})
	}
}

func TestAutomaticStoppedPreparationPreservesQueuedOperatorCancel(t *testing.T) {
	f := schedulingFixtureWithQueue(t, []int64{2})
	schedulingEnable(t, f, 0, true)
	schedulingGenerate(t, f, true)
	selectionNext(t, f, &refreshTestReader{})
	o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
	_, err := f.e.ControlOperation(t.Context(), selectionScope(t, f, attemptProject, f.writer, "write"), "explicit-cancel", o.ID, OperationControl{ExpectedRevision: o.Revision, Action: "cancel"})
	if err != nil {
		t.Fatal(err)
	}
	f.e.schedulingNow = func() time.Time { return time.Now().Add(time.Hour) }
	schedulingGenerate(t, f, false)
	final := cliWaitRead(t, f, o.ID)
	if final.State != "cancelled" || final.AttemptID != "" {
		t.Fatal(final)
	}
}

func TestAutomaticStoppedPreparationRejectsRetainedProviderArtifacts(t *testing.T) {
	for _, table := range []string{"review_cli_preflight", "review_hosted_preflight"} {
		t.Run(table, func(t *testing.T) {
			f := schedulingFixtureWithQueue(t, []int64{2})
			schedulingEnable(t, f, 0, true)
			schedulingGenerate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
			a := f.start(t, attemptProject, Receipt{ID: o.ID})
			if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "cancelled", "supervisor_stopping", ""); err != nil {
				t.Fatal(err)
			}
			admissionSQL(t, f, "INSERT INTO "+table+"(attempt_id,project_id,body_json) VALUES(?,?,?)", a.ID, attemptProject, "{}")
			// The stopped request is never reused, but its lane gets a new one.
			stopped := cliWaitRead(t, f, o.ID)
			f.e.schedulingNow = func() time.Time { return time.Now().Add(time.Hour) }
			schedulingGenerate(t, f, true)
			if after := cliWaitRead(t, f, o.ID); !reflect.DeepEqual(after, stopped) {
				t.Fatal("a stopped request with provider work was reused", after)
			}
			if run := schedulingLatest(t, f); run.State != "queued" || run.OperationID != "" {
				t.Fatal("no new walk followed", run)
			}
		})
	}
}

func assertDetachedPreparationHistory(t *testing.T, f *attemptFixture, expected Operation, detached Attempt) {
	t.Helper()
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		next, err := readOperationBase(ctx, tx, expected.ProjectID, expected.ID)
		if err != nil {
			return err
		}
		if next.State != "queued" || next.Reason != "" || next.AttemptID != "" || next.Revision != expected.Revision {
			t.Fatalf("retry did not leave the original operation queued without a wait: %+v", next)
		}
		old, err := readAttempt(ctx, tx, next.ProjectID, detached.ID)
		if err != nil {
			return err
		}
		if old.OperationID != next.ID || !reflect.DeepEqual(old, detached) {
			t.Fatalf("detached attempt did not retain its original history: %+v", old)
		}
		// Backup's snapshot selector only visits rows with retained wait
		// reasons, so call the history validator for this blank-reason row.
		return validateOperationWaitHistory(ctx, tx, next)
	}); err != nil {
		t.Fatalf("requeued operation did not accept its detached preparation history: %v", err)
	}
}
