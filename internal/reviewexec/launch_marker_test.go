package reviewexec

import (
	"context"
	"testing"
	"time"
)

func admitForLaunch(t *testing.T, f *attemptFixture, r Receipt, channel string) Attempt {
	t.Helper()
	a := f.start(t, attemptProject, r)
	intent := ""
	if channel == "hosted" {
		intent = "synthetic-intent-" + a.ID
	}
	a, err := f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, attemptAnchor(attemptProject, 2), intent)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func storedReason(t *testing.T, f *attemptFixture, id string) string {
	t.Helper()
	var reason string
	if err := f.store.DB().QueryRow(`SELECT reason FROM review_operations WHERE id=?`, id).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

func TestAdmittedUnsentReviewReturnsToQueueUntilLimit(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			f := supervisorFixture(t)
			r := f.enqueue(t, attemptProject, "unsent-request", channel, 2, 1)
			before := cliWaitRead(t, f, r.ID)
			for range interruptedPreparationLimit {
				a := admitForLaunch(t, f, r, channel)
				if storedReason(t, f, r.ID) != launchPendingReason || cliWaitRead(t, f, r.ID).Reason != "" {
					t.Fatal("admission left no marker, or a reader shows it")
				}
				page, err := f.e.ListOperations(t.Context(), f.scope(t, attemptProject, f.writer, false), OperationListOptions{Limit: 10})
				if err != nil || len(page.Items) != 1 || page.Items[0].Reason != "" {
					t.Fatal("the list shows the local marker", page, err)
				}
				if err := f.e.RecoverInterrupted(t.Context()); err != nil {
					t.Fatal(err)
				}
				interruptedRequeued(t, f, before, a)
			}
			last := admitForLaunch(t, f, r, channel)
			if err := f.e.RecoverInterrupted(t.Context()); err != nil {
				t.Fatal(err)
			}
			if o := cliWaitRead(t, f, r.ID); o.State != "cancelled" || o.Reason != supervisorInterruptedReason || o.AttemptID != last.ID {
				t.Fatal("repeated interruption did not stop at its limit", o)
			}
			if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`) != 0 {
				t.Fatal("an unsent review kept its lane")
			}
			interruptedSnapshotsValid(t, f)
		})
	}
}

func TestPossiblySentReviewIsNeverQueuedAgain(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		for _, trace := range []string{"launched", "earlier_release", "launch_evidence"} {
			t.Run(channel+"/"+trace, func(t *testing.T) {
				f := supervisorFixture(t)
				r := f.enqueue(t, attemptProject, "possibly-sent", channel, 2, 1)
				a := admitForLaunch(t, f, r, channel)
				var err error
				switch trace {
				case "launched":
					if err = f.e.BeginLaunch(t.Context(), a); err == nil && f.e.BeginLaunch(t.Context(), a) == nil {
						t.Fatal("one attempt launched twice")
					}
				case "earlier_release":
					_, err = f.store.DB().Exec(`UPDATE review_operations SET reason='' WHERE id=?`, r.ID)
				case "launch_evidence":
					_, err = f.store.DB().Exec(`INSERT INTO review_activity_evidence(attempt_id,project_id,body_json) VALUES(?,?,'{}')`, a.ID, attemptProject)
				}
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := f.e.RecoverInterrupted(t.Context()); err != nil {
						t.Fatal(err)
					}
					if o := cliWaitRead(t, f, r.ID); o.State != "uncertain" || o.AttemptID != a.ID {
						t.Fatal("a possibly sent review was released", o)
					}
				}
				if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`) != 1 {
					t.Fatal("a possibly sent review lost its lane")
				}
			})
		}
	}
}

func TestLaunchMarkerMovesOnlyForItsOwnUnsentAttempt(t *testing.T) {
	f := supervisorFixture(t)
	r := f.enqueue(t, attemptProject, "marker-owner", "cli", 2, 1)
	a := admitForLaunch(t, f, r, "cli")
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.e.BeginLaunch(stopped, a); err == nil || storedReason(t, f, r.ID) != launchPendingReason {
		t.Fatal("a stopped launch was allowed or recorded", err)
	}
	other := a
	other.ID = "review_attempt_00000000000000000000000000000000"
	if f.e.BeginLaunch(t.Context(), other) == nil || f.e.RetractLaunch(other) == nil {
		t.Fatal("another attempt moved the marker")
	}
	if err := f.e.BeginLaunch(t.Context(), a); err != nil || storedReason(t, f, r.ID) != "" {
		t.Fatal("launch was not recorded", err)
	}
	for range 2 {
		if err := f.e.RetractLaunch(a); err != nil || storedReason(t, f, r.ID) != launchPendingReason {
			t.Fatal("a proven unsent launch was not taken back", err)
		}
	}
	if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "uncertain", "synthetic_unknown", ""); err != nil {
		t.Fatal(err)
	}
	if f.e.BeginLaunch(t.Context(), a) == nil || f.e.RetractLaunch(a) == nil || storedReason(t, f, r.ID) != "synthetic_unknown" {
		t.Fatal("a settled attempt could still launch or be taken back")
	}
}

func TestUnsentAdmittedReviewCanFollowChangedBase(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			f := supervisorFixture(t)
			r := f.enqueue(t, attemptProject, "unsent-then-moved", channel, 2, 1)
			admitForLaunch(t, f, r, channel)
			if err := f.e.RecoverInterrupted(t.Context()); err != nil {
				t.Fatal(err)
			}
			retry := f.start(t, attemptProject, r)
			old := cliWaitRead(t, f, r.ID)
			next, err := f.e.replacePreparingIntent(t.Context(), old, retry, freshIntentBaseSource(old))
			if err != nil || next.State != "queued" {
				t.Fatal("an unsent attempt blocked the new base", next, err)
			}
			interruptedSnapshotsValid(t, f)
		})
	}
}

func TestStopAroundLaunchSendsAtMostOnce(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		for _, point := range []string{"before_launch", "after_launch"} {
			t.Run(channel+"/"+point, func(t *testing.T) {
				f := supervisorFixture(t)
				r := f.enqueue(t, attemptProject, "stopped-launch", channel, 2, 1)
				sent := 0
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				first := &controlledDriver{dispatch: func(ctx context.Context, _ Operation, a Attempt, _ func(context.Context, string) error) (Result, error) {
					if point == "after_launch" {
						if err := f.e.BeginLaunch(ctx, a); err != nil {
							return Result{}, err
						}
						sent++
						stop()
						return Result{State: "uncertain", Reason: "trigger_post_unproven"}, nil
					}
					stop()
					if f.e.BeginLaunch(ctx, a) == nil {
						t.Error("a stopped dispatch was allowed to launch")
					}
					return Result{State: "failed", Reason: "admission_changed"}, nil
				}}
				done, err := f.e.Start(ctx, map[string]Driver{"test-capability": first, "other-account": first})
				if err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil || first.calls.Load() != 1 {
					t.Fatal("stop failed", first.calls.Load(), err)
				}
				want := "completed"
				if point == "after_launch" {
					want = "uncertain"
				}
				restarted, cancel := context.WithCancel(t.Context())
				defer cancel()
				second := &controlledDriver{dispatch: func(ctx context.Context, o Operation, a Attempt, _ func(context.Context, string) error) (Result, error) {
					if err := f.e.BeginLaunch(ctx, a); err != nil {
						return Result{}, err
					}
					sent++
					result := Result{State: "completed", Reason: "synthetic_capture"}
					if o.Channel == "hosted" {
						result.ExternalID = "77"
					}
					return result, nil
				}}
				done, err = f.e.Start(restarted, map[string]Driver{"test-capability": second, "other-account": second})
				if err != nil {
					t.Fatal(err)
				}
				waitSupervisor(t, "restarted request did not settle", func() bool { return cliWaitRead(t, f, r.ID).State == want })
				cancel()
				if err := <-done; err != nil || sent != 1 {
					t.Fatal("the review was not sent exactly once", sent, err)
				}
				interruptedSnapshotsValid(t, f)
			})
		}
	}
}

// markLaunched records that the attempt's request left, as a driver does.
func markLaunched(t *testing.T, e *Engine, a Attempt) {
	t.Helper()
	if err := e.BeginLaunch(t.Context(), a); err != nil {
		t.Fatal(err)
	}
}

func TestUnrecordedLaunchReturnsToQueue(t *testing.T) {
	previous := interruptedPreparationBackoff
	interruptedPreparationBackoff = time.Millisecond
	t.Cleanup(func() { interruptedPreparationBackoff = previous })
	for _, launched := range []bool{false, true} {
		f := supervisorFixture(t)
		r := f.enqueue(t, attemptProject, "unrecorded-launch", "cli", 2, 1)
		before := cliWaitRead(t, f, r.ID)
		var a Attempt
		driver := &controlledDriver{dispatch: func(ctx context.Context, _ Operation, current Attempt, _ func(context.Context, string) error) (Result, error) {
			a = current
			if launched {
				markLaunched(t, f.e, a)
			}
			return Result{State: "failed", Reason: LaunchUnrecordedReason}, nil
		}}
		if err := f.e.processNext(t.Context(), map[string]Driver{"test-capability": driver, "other-account": driver}); err != nil {
			t.Fatal(err)
		}
		if !launched {
			interruptedRequeued(t, f, before, a)
			// Its checkout is unused once the request has moved on.
			if disposable, err := f.e.WorkspaceDisposable(t.Context(), "test-capability", a.ID, time.Now().Add(time.Hour)); err != nil || !disposable {
				t.Fatal("an unsent attempt kept its checkout", disposable, err)
			}
		} else if o := cliWaitRead(t, f, r.ID); o.State != "failed" || o.Reason != "admission_changed" {
			t.Fatal("an ordinary refusal changed", o)
		}
	}
}

func TestDispatchHoldStopsTheLaunchItself(t *testing.T) {
	f := supervisorFixture(t)
	r := f.enqueue(t, attemptProject, "held-launch", "cli", 2, 1)
	a := admitForLaunch(t, f, r, "cli")
	holdCLIDispatch(t, f)
	if err := f.e.BeginLaunch(t.Context(), a); !dispatchHeld(err) || storedReason(t, f, r.ID) != launchPendingReason {
		t.Fatal("a held channel recorded a launch", err)
	}
}
