package reviewexec

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func holdAutomaticCLISource(t *testing.T, f *attemptFixture, o Operation, reason string) Attempt {
	t.Helper()
	a := f.start(t, attemptProject, Receipt{ID: o.ID})
	held, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", reason, "")
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func TestAutomaticCLITransientSourceRetryPreservesQueueAndHistory(t *testing.T) {
	for _, reason := range []string{transientCLISourceHold, legacyCLISourceHold, cliAllowanceLookupHold, cliAllowanceTimeoutHold, overloadedCLISourceHold} {
		t.Run(reason, func(t *testing.T) {
			f := schedulingFixture(t)
			schedulingCLIEnable(t, f, 0, true)
			schedulingCLIGenerate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			run := schedulingLatest(t, f)
			front := cliWaitRead(t, f, run.OperationID)
			if front.PullNumber != 2 {
				t.Fatal(front)
			}
			held := holdAutomaticCLISource(t, f, front, reason)
			stopped := cliWaitRead(t, f, front.ID)
			heldAt, _ := attemptRecordedTime(stopped.UpdatedAt)
			delay := unusedPreparationRetrySchedule[0]
			now := heldAt.Add(delay - time.Nanosecond)
			f.e.schedulingNow = func() time.Time { return now }

			// A later PR can acquire its own request while the front is held.
			schedulingCLIGenerate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			successor := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
			if successor.PullNumber != 4 || successor.State != "queued" {
				t.Fatal(successor)
			}
			schedulingCLIGenerate(t, f, false)
			now = heldAt.Add(delay)
			if reason == legacyCLISourceHold {
				schedulingCLIGenerate(t, f, false)
				refresh := refreshEnqueue(t, f, "exact-source-recovered", refreshRequest())
				worked, err := f.e.refreshNext(t.Context(), map[string]TargetReader{"test-capability": &refreshTestReader{}})
				if err != nil || !worked || refreshRead(t, f, refresh.ID).State != "completed" {
					t.Fatal(worked, err)
				}
			}

			schedulingCLIGenerate(t, f, true)
			retried := cliWaitRead(t, f, front.ID)
			if retried.State != "queued" || retried.Revision != stopped.Revision+1 || retried.AttemptID != "" ||
				retried.CreatedAt != front.CreatedAt || !reflect.DeepEqual(successor, cliWaitRead(t, f, successor.ID)) ||
				!reflect.DeepEqual(run, selectionRead(t, f, run.ID)) {
				t.Fatal(retried)
			}
			if n := attemptCount(t, f.store, "SELECT count(*) FROM review_operations"); n != 2 {
				t.Fatal("retry created another operation", n)
			}
			if n := attemptCount(t, f.store, "SELECT count(*) FROM review_execution_attempts"); n != 1 {
				t.Fatal("scheduling retry started an attempt", n)
			}
			old, err := readAttempt(t.Context(), f.store.DB(), attemptProject, held.ID)
			if err != nil || !reflect.DeepEqual(held, old) {
				t.Fatal(old, err)
			}
			if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				return ValidateOperationWaitsSnapshot(ctx, tx)
			}); err != nil {
				t.Fatal("historical attempt failed backup validation", err)
			}
			assertDetachedPreparationHistory(t, f, retried, held)
			if reason == cliAllowanceLookupHold || reason == cliAllowanceTimeoutHold {
				var action, attempt string
				err := f.store.DB().QueryRow(`SELECT json_extract(payload_json,'$.action'),json_extract(payload_json,'$.attempt_id')
				 FROM events WHERE project_id=? AND event_type='review.operation_updated' AND resource_id=? AND revision=?`, attemptProject, retried.ID, retried.Revision).Scan(&action, &attempt)
				if err != nil || action != "retry_allowance_lookup" || attempt != held.ID {
					t.Fatal("allowance retry lost its original attempt attribution", action, attempt, err)
				}
			}
			a, err := f.e.StartAttempt(t.Context(), attemptProject, successor.ID)
			if err != nil || a.ID != "" {
				t.Fatal("successor bypassed earlier eligible request", a, err)
			}

			if reason != legacyCLISourceHold {
				// A transient hold keeps retrying on the growing schedule.
				again := holdAutomaticCLISource(t, f, retried, reason)
				againAt, _ := attemptRecordedTime(cliWaitRead(t, f, front.ID).UpdatedAt)
				now = againAt.Add(unusedPreparationRetrySchedule[1] - time.Nanosecond)
				schedulingCLIGenerate(t, f, false)
				if early := cliWaitRead(t, f, front.ID); early.AttemptID != again.ID || early.State != "held" {
					t.Fatal("second retry ran before its backoff", early)
				}
				now = againAt.Add(unusedPreparationRetrySchedule[1])
				schedulingCLIGenerate(t, f, true)
				second := cliWaitRead(t, f, front.ID)
				if second.State != "queued" {
					t.Fatal("transient hold did not retry a second time", second)
				}
				assertDetachedPreparationHistory(t, f, second, again)
				if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
					return ValidateOperationWaitsSnapshot(ctx, tx)
				}); err != nil {
					t.Fatal("repeated retries failed backup validation", err)
				}
				return
			}
			// A legacy generic hold needs fresh proof of a recovered read each time.
			heldAgain := holdAutomaticCLISource(t, f, retried, legacyCLISourceHold)
			now = now.Add(2 * unusedPreparationRetrySchedule[1])
			schedulingCLIGenerate(t, f, false)
			if final := cliWaitRead(t, f, front.ID); final.AttemptID != heldAgain.ID || final.State != "held" {
				t.Fatal("legacy retry ran without recovered source proof", final)
			}
		})
	}
}

func TestLegacyCLISourceRecoveryFindsCurrentBaseAmongCompletedRefreshes(t *testing.T) {
	f := schedulingFixture(t)
	heldAt := time.Now().UTC().Add(-time.Minute)
	complete := func(key string, reader *refreshTestReader) string {
		t.Helper()
		refresh := refreshEnqueue(t, f, key, refreshRequest())
		worked, err := f.e.refreshNext(t.Context(), map[string]TargetReader{"test-capability": reader})
		if err != nil || !worked || refreshRead(t, f, refresh.ID).State != "completed" {
			t.Fatalf("refresh %q: worked=%t err=%v", key, worked, err)
		}
		return refresh.ID
	}
	matching := complete("matching-base", &refreshTestReader{})
	different := complete("different-base", &refreshTestReader{pull: func(_ context.Context, _ string, number int64) (reviewprovider.Pull, error) {
		return reviewprovider.Pull{
			Number: number, RepositoryID: 801, State: "open", HeadSHA: strings.Repeat("a", 40),
			BaseSHA: strings.Repeat("c", 40), BaseRef: "main", ChangedFiles: 1,
		}, nil
	}})
	admissionSQL(t, f, `UPDATE review_source_refreshes SET updated_at=? WHERE id=?`,
		heldAt.Add(time.Second).Format(time.RFC3339Nano), matching)
	admissionSQL(t, f, `UPDATE review_source_refreshes SET updated_at=? WHERE id=?`,
		heldAt.Add(2*time.Second).Format(time.RFC3339Nano), different)

	err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		refresh, err := readSourceRefreshMetadata(ctx, tx, attemptProject, matching)
		if err != nil {
			return err
		}
		source := refresh.Observation
		o := Operation{ProjectID: attemptProject, PullNumber: source.PullNumber, HeadSHA: source.HeadSHA,
			CapabilityFingerprint: refresh.fingerprint, UpdatedAt: heldAt.Format(time.RFC3339Nano)}
		frame := sourceFrame{repository: refresh.repositoryID, configuration: refresh.ConfigurationRevision}
		plan := SourcePlan{Pull: reviewprovider.Pull{BaseSHA: source.BaseSHA, BaseRef: source.BaseRef},
			ParentPullNumber: source.ParentPullNumber, ParentSHA: source.ParentSHA}
		if ok, err := legacyCLISourceRecovered(ctx, tx, o, frame, plan, heldAt); err != nil || !ok {
			t.Fatalf("current base with an earlier observation: ok=%t err=%v", ok, err)
		}
		plan.Pull.BaseSHA = strings.Repeat("d", 40)
		if ok, err := legacyCLISourceRecovered(ctx, tx, o, frame, plan, heldAt); err != nil || ok {
			t.Fatalf("unobserved base: ok=%t err=%v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticCLITransientSourceRetryRefusesAttemptWithAllowance(t *testing.T) {
	for _, reason := range []string{transientCLISourceHold, cliAllowanceLookupHold} {
		t.Run(reason, func(t *testing.T) {
			f := schedulingFixtureWithQueue(t, []int64{2})
			schedulingCLIEnable(t, f, 0, true)
			schedulingCLIGenerate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
			a := f.start(t, attemptProject, Receipt{ID: o.ID})
			input := CLIAllowanceObservation{Anchor: attemptAnchor(attemptProject, 2), ObservedAt: stamp(), Remaining: 0, Limit: 3, FullCapacityInMS: 86400000, RollingWindowMS: 86400000, ChangedFiles: 2}
			if err := f.e.RecordCLIExhaustion(t.Context(), attemptProject, a.ID, a.Revision, input); err != nil {
				t.Fatal(err)
			}
			if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", reason, ""); err != nil {
				t.Fatal(err)
			}
			f.e.schedulingNow = func() time.Time { return time.Now().Add(time.Minute) }
			schedulingCLIGenerate(t, f, false)
		})
	}
}

// A transient GitHub source failure (FireController #135 CLI and nine Hosted
// lanes on 9 Dec 2026) retries on the shared schedule on both lanes; once it
// runs out the lane stays held and counts as a stuck review.
func TestAutomaticTransientSourceRetryBothLanesUntilScheduleEnds(t *testing.T) {
	for _, lane := range []struct{ channel, reason string }{{"cli", transientCLISourceHold}, {"hosted", transientCLISourceHold}, {"hosted", overloadedHostedAllowanceHold}} {
		channel, reason := lane.channel, lane.reason
		t.Run(channel+"/"+reason, func(t *testing.T) {
			enable, generate := schedulingLaneHelpers(channel)
			f := schedulingFixtureWithQueue(t, []int64{2})
			enable(t, f, 0, true)
			generate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
			if o.Channel != channel {
				t.Fatal(o)
			}
			now := time.Now()
			f.e.schedulingNow = func() time.Time { return now }
			faulty := func() bool {
				var n int
				if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_operations o WHERE o.id=? AND `+FaultStopSQL("o"), o.ID).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n == 1
			}
			for i, delay := range unusedPreparationRetrySchedule {
				held := holdAutomaticCLISource(t, f, cliWaitRead(t, f, o.ID), reason)
				if faulty() {
					t.Fatal("retrying hold alerted as stuck", i)
				}
				heldAt, _ := attemptRecordedTime(cliWaitRead(t, f, o.ID).UpdatedAt)
				for _, delta := range []time.Duration{-time.Second, time.Second} {
					var overdue bool
					cutoff := heldAt.Add(delay + delta).UTC().Format(time.RFC3339Nano)
					if err := f.store.DB().QueryRow(`SELECT `+PreparationRetryOverdueSQL("o")+` FROM review_operations o WHERE id=?`, cutoff, o.ID).Scan(&overdue); err != nil || overdue != (delta > 0) {
						t.Fatalf("retry %d at %v: overdue=%v err=%v", i, delta, overdue, err)
					}
				}
				now = heldAt.Add(delay - time.Nanosecond)
				generate(t, f, false)
				if early := cliWaitRead(t, f, o.ID); early.AttemptID != held.ID {
					t.Fatal("retry ran before its backoff", i, early)
				}
				now = heldAt.Add(delay)
				generate(t, f, true)
				if retried := cliWaitRead(t, f, o.ID); retried.State != "queued" {
					t.Fatal("transient hold did not retry", i, retried)
				}
			}
			last := holdAutomaticCLISource(t, f, cliWaitRead(t, f, o.ID), reason)
			now = now.Add(2 * time.Hour)
			generate(t, f, false)
			if final := cliWaitRead(t, f, o.ID); final.AttemptID != last.ID || final.State != "held" {
				t.Fatal("retries did not stop at the end of the schedule", final)
			}
			if !faulty() {
				t.Fatal("exhausted transient hold did not alert")
			}
			// Closing the lane by hand ends the wait: the stop alerts no more.
			lane := roundRead(t, f, 2, channel)
			if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "close-stuck-"+channel, 2, channel, RoundControlRequest{ExpectedRevision: &lane.Revision, Action: "close"}); err != nil {
				t.Fatal(err)
			}
			if faulty() {
				t.Fatal("stop on a lane closed by hand still alerted")
			}
			if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				return ValidateOperationWaitsSnapshot(ctx, tx)
			}); err != nil {
				t.Fatal("retry history failed backup validation", err)
			}
		})
	}
}

// A stop no wait or retry owns is a fault but not proven permanent: a deploy
// cut off FireController #225's CLI review on 21 Dec 2026 and its lane sat on
// "Tried this commit". Automatic scheduling reviews the PR again, as a new
// request, on the shared schedule; once that runs out the stop alerts.
func TestAutomaticFaultStopRetriesUntilScheduleEnds(t *testing.T) {
	for _, lane := range []struct{ channel, state, reason string }{
		{"cli", "failed", CLIRestartSettlementReason}, {"cli", "held", "unclassified_fault"}, {"hosted", "held", "unclassified_fault"},
	} {
		t.Run(lane.channel+"/"+lane.state+"/"+lane.reason, func(t *testing.T) {
			enable, generate := schedulingLaneHelpers(lane.channel)
			f := schedulingFixtureWithQueue(t, []int64{2})
			completionNoticeSchema(t, f)
			admissionSQL(t, f, `INSERT INTO workers VALUES(?, 'participant', 'Participant')`, attemptProject)
			if _, err := f.e.ConfigureFollowing(t.Context(), followingScope(t, f, "participant"), "follow-front", 2, followingInput(0, true)); err != nil {
				t.Fatal(err)
			}
			enable(t, f, 0, true)
			now := time.Now()
			f.e.schedulingNow = func() time.Time { return now }
			generate(t, f, true)
			selectionNext(t, f, &refreshTestReader{})
			o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
			faulty := func(id string) bool {
				var n int
				if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_operations o WHERE o.id=? AND `+FaultStopSQL("o"), id).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n == 1
			}
			stop := func(o Operation) time.Time {
				a := f.start(t, attemptProject, Receipt{ID: o.ID})
				if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, lane.state, lane.reason, ""); err != nil {
					t.Fatal(err)
				}
				at, _ := attemptRecordedTime(cliWaitRead(t, f, o.ID).UpdatedAt)
				return at
			}
			for i, delay := range unusedPreparationRetrySchedule {
				at := stop(o)
				if faulty(o.ID) {
					t.Fatal("retrying fault stop alerted as stuck", i)
				}
				now = at.Add(delay - time.Nanosecond)
				generate(t, f, false)
				now = at.Add(delay)
				generate(t, f, true)
				selectionNext(t, f, &refreshTestReader{})
				next := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
				if next.ID == o.ID || next.PullNumber != 2 || next.State != "queued" || next.HeadSHA != o.HeadSHA {
					t.Fatal("fault stop did not retry as a new request", i, next)
				}
				o = next
			}
			stop(o)
			now = now.Add(2 * time.Hour)
			generate(t, f, false)
			if !faulty(o.ID) {
				t.Fatal("exhausted fault retries did not alert")
			}
			// Instance health sends the one alert (FaultStopSQL above); no
			// stop along the way messaged the PR's owner.
			if n := completionNoticeCount(t, f); n != 0 {
				t.Fatal("retrying fault stops sent notices", n)
			}
		})
	}
	// Normal stops keep their own waits and owners. A review that ran out of
	// time alerts at once and is not repeated on the same commit.
	for reason, alerts := range map[string]bool{"pull_draft": false, CLITimeLimitReason: true} {
		automaticStopIsNotRetried(t, reason, alerts)
	}
}

func automaticStopIsNotRetried(t *testing.T, reason string, alerts bool) {
	t.Helper()
	f := schedulingFixtureWithQueue(t, []int64{2})
	schedulingCLIEnable(t, f, 0, true)
	now := time.Now()
	f.e.schedulingNow = func() time.Time { return now }
	schedulingCLIGenerate(t, f, true)
	selectionNext(t, f, &refreshTestReader{})
	o := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
	if alerts {
		a := f.start(t, attemptProject, Receipt{ID: o.ID})
		if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "failed", reason, ""); err != nil {
			t.Fatal(err)
		}
	} else {
		holdAutomaticCLISource(t, f, o, reason)
	}
	for range 3 {
		now = now.Add(time.Hour)
		schedulingCLIGenerate(t, f, false)
	}
	var faulty bool
	if err := f.store.DB().QueryRow(`SELECT EXISTS(SELECT 1 FROM review_operations o WHERE o.id=? AND `+FaultStopSQL("o")+`)`, o.ID).Scan(&faulty); err != nil || faulty != alerts {
		t.Fatal("wrong alert for a stop that is not retried", reason, faulty, err)
	}
}

func TestPreparationRetryWaitsForHostedChat(t *testing.T) {
	f := schedulingFixtureWithQueue(t, []int64{2})
	o := f.enqueue(t, attemptProject, "missed", "hosted", 2, 1)
	holdAutomaticCLISource(t, f, cliWaitRead(t, f, o.ID), transientCLISourceHold)
	seedOpenPull(t, f, attemptProject, 2, strings.Repeat("a", 40), "main")
	now := time.Now().UTC()
	chatLimitElsewhere(t, f, now.Add(time.Hour))
	if err := readOnly(t.Context(), f.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		for _, after := range []time.Duration{20 * time.Minute, 61 * time.Minute} {
			expected, err := PreparationRetryExpected(ctx, tx, attemptProject, "hosted", o.ID, now.Add(after), now.Add(after-15*time.Minute))
			if err != nil || expected != (after > time.Hour) {
				t.Fatal("chat cooldown", after, expected, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
