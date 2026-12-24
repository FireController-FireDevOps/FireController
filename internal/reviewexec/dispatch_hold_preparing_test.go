package reviewexec

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// A hold on starting reviews that arrives while one is being prepared returns
// the request to the queue. Publishing the released attempt used to fail, which
// stopped the review supervisor and with it the whole service.
func TestDispatchHoldDuringPreparationKeepsTheRequest(t *testing.T) {
	for channel, setting := range map[string]string{"cli": settingsmodel.CLIDispatch, "hosted": settingsmodel.HostedDispatch} {
		t.Run(channel, func(t *testing.T) {
			f := newTurnFixture(t, channel, 2, 4)
			f.releaseDuringPreparation(t, func(Attempt) { holdDispatch(t, f.attemptFixture, setting) })
		})
	}
}

// A Hosted request released after CodeRabbit said a review is available keeps
// that answer. The backup check must accept it as
// history.
func TestReleasedHostedPreparationKeepsItsAnswer(t *testing.T) {
	for reason, release := range map[string]func(*testing.T, *turnFixture){
		DispatchHeldReason: func(t *testing.T, f *turnFixture) {
			holdDispatch(t, f.attemptFixture, settingsmodel.HostedDispatch)
		},
		ReviewOrderChangedReason: func(t *testing.T, f *turnFixture) {
			f.ask(t, 4)
			f.promote(t, 4)
		},
	} {
		t.Run(reason, func(t *testing.T) {
			f := newTurnFixture(t, "hosted", 2, 4)
			var released Attempt
			f.releaseDuringPreparation(t, func(a Attempt) {
				released = a
				recordHostedAvailable(t, f, a)
				release(t, f)
			})
			if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_transitions WHERE attempt_id=? AND revision=2 AND state='held' AND reason=?`, released.ID, reason) != 1 ||
				attemptCount(t, f.store, `SELECT count(*) FROM review_hosted_preflight WHERE attempt_id=?`, released.ID) != 1 {
				t.Fatal("the released attempt lost its reason or its answer")
			}
			check := func(damage string) (allowance, waits error) {
				t.Helper()
				tx, err := f.store.DB().BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if damage != "" {
					if _, err := tx.Exec(damage, released.ID); err != nil {
						t.Fatal(err)
					}
				}
				return ValidateAllowanceSnapshot(t.Context(), tx), ValidateOperationWaitsSnapshot(t.Context(), tx)
			}
			if allowance, waits := check(""); allowance != nil || waits != nil {
				t.Fatal("the backup check refuses the released request", allowance, waits)
			}
			// An attempt that still holds a slot was not released.
			if allowance, waits := check(`INSERT INTO review_execution_reservations(provider,repository_id,pull_number,action_class,account,attempt_id) VALUES('coderabbit',801,99,'hosted','other-account',?)`); allowance == nil || waits == nil {
				t.Fatal("the backup check accepts a damaged release", allowance, waits)
			}
		})
	}
}

// releaseDuringPreparation runs one supervisor pass in which act happens after
// PR 2 was prepared and before it is admitted, and checks that nothing was sent
// and that the request is back in the queue.
func (f *turnFixture) releaseDuringPreparation(t *testing.T, act func(Attempt)) {
	t.Helper()
	r := f.ask(t, 2)
	driver := &controlledDriver{prepare: func(_ context.Context, _ Operation, _ Configuration, a Attempt) (Preparation, error) {
		act(a)
		anchor := attemptAnchor(attemptProject, 2)
		anchor.ObservedAt = stamp()
		return Preparation{Anchor: anchor, Intent: map[string]string{"hosted": "marker"}[f.channel]}, nil
	}}
	if err := f.e.processNext(t.Context(), map[string]Driver{"test-capability": driver}); err != nil {
		t.Fatal("the release stopped the review supervisor", err)
	}
	if o := cliWaitRead(t, f.attemptFixture, r.ID); o.State != "queued" || o.AttemptID != "" || driver.calls.Load() != 0 {
		t.Fatal("the request did not go back to the queue", o)
	}
}

// recordHostedAvailable retains CodeRabbit's answer that a review can start.
func recordHostedAvailable(t *testing.T, f *turnFixture, a Attempt) {
	t.Helper()
	q, _, err := f.e.BeginHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, attemptAnchor(attemptProject, 2), reviewprovider.Author{ID: 12, Login: "poster", Kind: "User"}, reviewprovider.Author{ID: 30, Login: "coderabbitai[bot]", Kind: "Bot"})
	if err == nil {
		q, err = f.e.ConfirmHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, hostedQueryComment(t, q))
	}
	if err != nil {
		t.Fatal(err)
	}
	checksum := strings.Repeat("c", 64)
	if err := f.e.RecordHostedAllowance(t.Context(), attemptProject, a.ID, 1, HostedAllowanceInput{QueryID: q.ID, Anchor: q.Anchor, ObservedAt: stamp(), ChangedFiles: 2, CaptureID: "review_capture_" + checksum[:32], CaptureSHA256: checksum, CaptureBytes: 1234,
		Observation: reviewprovider.HostedAllowanceObservation{State: "available_observed", Reason: "provider_available_observed", QueryCommentID: q.Comment.ID, ResponseCommentID: 92, QueryCreatedAt: q.Comment.CreatedAt, ResponseCreatedAt: q.Comment.CreatedAt.Add(time.Nanosecond)}}); err != nil {
		t.Fatal(err)
	}
}
