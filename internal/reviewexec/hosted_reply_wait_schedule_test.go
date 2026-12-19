package reviewexec

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"
)

// Ben's Hosted reply-wait design (behaviour register B01). It was removed once
// without his OK; changing any value here needs his OK first.
func TestHostedReplyWaitScheduleIsBensDesign(t *testing.T) {
	want := []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute}
	if !slices.Equal(hostedReplyWaitSchedule, want) {
		t.Fatalf("backoff steps %v, want %v", hostedReplyWaitSchedule, want)
	}
	if hostedReplyWaitWindow != 2*time.Hour || hostedReplyWaitGenerations != 3 || hostedReplyFirstWait != 10*time.Minute || hostedReplyReaskWait != 30*time.Minute {
		t.Fatal("window, chain cap, first wait or re-ask wait changed", hostedReplyWaitWindow, hostedReplyWaitGenerations, hostedReplyFirstWait, hostedReplyReaskWait)
	}

	// Steps apply by check count, the last repeats, and no check passes the deadline.
	start := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	far := start.Add(24 * time.Hour)
	for checks, step := range []time.Duration{2, 5, 10, 20, 30, 30} {
		if got := nextReplyCheck(int64(checks), start, far); got != start.Add(step*time.Minute) {
			t.Fatalf("check %d due %v, want +%dm", checks, got.Sub(start), step)
		}
	}
	if got := nextReplyCheck(2, start, start.Add(hostedReplyFirstWait-time.Minute)); got != start.Add(hostedReplyFirstWait-time.Minute) {
		t.Fatal("check passed the wait's deadline", got)
	}
}

func TestHostedReplyWaitProjectionOrdersEqualCreationByID(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)

	o := f.enqueue(t, attemptProject, "equal-time-wait", "hosted", 2, 1)
	attempt := f.start(t, attemptProject, o)
	if _, err := f.e.Advance(t.Context(), attemptProject, attempt.ID, attempt.Revision, "held", HostedReplyWaitReason, ""); err != nil {
		t.Fatal(err)
	}
	storedTime := time.Now().UTC()
	at, next, deadline := storedTime.Format(time.RFC3339Nano), storedTime.Add(time.Minute).Format(time.RFC3339Nano), storedTime.Add(time.Hour).Format(time.RFC3339Nano)
	// Keep one valid retained wait and seed exact attempt/operation identity.
	if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO review_hosted_reply_waits
		(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,updated_at)
		SELECT id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'waiting',0,?,?,? FROM review_operations WHERE id=?`,
		next, deadline, at, o.ID); err != nil {
		t.Fatal(err)
	}
	read := func() *HostedReplyWait {
		t.Helper()
		var w *HostedReplyWait
		if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			w, err = readChannelHostedReplyWait(ctx, tx, attemptProject, 2)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return w
	}
	if w := read(); w == nil || w.OperationID != o.ID || w.State != "waiting" || w.NextCheckAt != next {
		t.Fatalf("no successor should preserve the ordinary wait: %+v", w)
	}
	sibling := func(id string) {
		t.Helper()
		if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO review_operations
			(id,project_id,actor_id,worker_id,configuration_revision,policy_revision,capability_fingerprint,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,allow_out_of_order,override_file_limit)
			SELECT ?,project_id,actor_id,worker_id,configuration_revision,policy_revision,capability_fingerprint,pull_number,channel,head_sha,'queued',1,'','',created_at,updated_at,allow_out_of_order,override_file_limit
			FROM review_operations WHERE id=?`, id, o.ID); err != nil {
			t.Fatal(err)
		}
	}
	earlier, later := "review_operation_"+strings.Repeat("0", 32), "review_operation_"+strings.Repeat("f", 32)
	if earlier >= o.ID || o.ID >= later {
		t.Fatal("fixture requires a middle operation ID")
	}
	sibling(earlier)
	if w := read(); w == nil || w.OperationID != o.ID {
		t.Fatalf("an equal-time smaller ID is not a successor: %+v", w)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `DELETE FROM review_operations WHERE id=?`, earlier); err != nil {
		t.Fatal(err)
	}
	sibling(later)
	if w := read(); w != nil {
		t.Fatalf("an equal-time larger ID supersedes the wait projection: %+v", w)
	}
	setCreated := func(id string, created time.Time) {
		t.Helper()
		if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE review_operations SET created_at=? WHERE id=?", created.Format(time.RFC3339Nano), id); err != nil {
			t.Fatal(err)
		}
	}
	base := storedTime.Truncate(time.Second)
	for _, spans := range [][2]time.Duration{{100 * time.Millisecond, 110 * time.Millisecond}, {0, time.Nanosecond}} {
		setCreated(o.ID, base.Add(spans[1]))
		setCreated(later, base.Add(spans[0]))
		if w := read(); w == nil || w.OperationID != o.ID {
			t.Fatalf("older timestamp must not supersede the wait: %+v", w)
		}
		setCreated(o.ID, base.Add(spans[0]))
		setCreated(later, base.Add(spans[1]))
		if w := read(); w != nil {
			t.Fatalf("later timestamp must supersede the wait: %+v", w)
		}
		// Adoption must use the same time ordering before publishing a
		// waiting/superseded state for this ordinary held operation.
		for _, newer := range []bool{true, false} {
			if !newer {
				setCreated(o.ID, base.Add(spans[1]))
				setCreated(later, base.Add(spans[0]))
			}
			err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, "DELETE FROM review_hosted_reply_waits WHERE operation_id=?", o.ID); err != nil {
					return err
				}
				return f.e.adoptHostedReplyWaits(ctx, tx, storedTime)
			})
			if err != nil {
				t.Fatal(err)
			}
			var state, outcome string
			if err := f.store.DB().QueryRowContext(t.Context(), "SELECT state,outcome FROM review_hosted_reply_waits WHERE operation_id=?", o.ID).Scan(&state, &outcome); err != nil {
				t.Fatal(err)
			}
			if newer && (state != "superseded" || outcome != "newer_request") || !newer && state != "waiting" {
				t.Fatalf("adoption with later successor=%v: %s (%s)", newer, state, outcome)
			}
		}

	}

}

func TestHostedReplyWaitPositiveDeadline(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
		want   string
	}{
		{"last instant", 0, "waiting"},
		{"overdue", time.Nanosecond, "expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAttemptFixture(t)
			f.configure(t, attemptProject, "test-capability", 0, false)

			o := f.enqueue(t, attemptProject, "deadline-wait", "hosted", 2, 1)
			a := f.start(t, attemptProject, o)
			if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", HostedReplyWaitReason, ""); err != nil {
				t.Fatal(err)
			}
			end := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
			now := end.Add(tc.offset)
			e, err := New(f.store, attemptCapabilities, WithExecutionClock(func() time.Time { return now }))
			if err != nil {
				t.Fatal(err)
			}
			stamp := end.Format(time.RFC3339Nano)
			if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO review_hosted_reply_waits
				(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,updated_at)
				SELECT id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'waiting',0,?,?,? FROM review_operations WHERE id=?`, stamp, stamp, stamp, o.ID); err != nil {
				t.Fatal(err)
			}
			wait, err := e.RecordHostedReplyCheck(t.Context(), HostedReplyCheck{OperationID: o.ID, ProjectID: attemptProject, PullNumber: 2, HeadSHA: strings.Repeat("a", 40)},
				HostedReplyObservation{Open: true, CurrentHeadSHA: strings.Repeat("a", 40), Replied: true, RetryNotBefore: end.Add(time.Minute)})
			if err != nil || wait.State != tc.want || wait.ReplacementOperationID != "" {
				t.Fatalf("wait=%+v err=%v", wait, err)
			}
			if tc.offset == 0 && (wait.Checks != 1 || wait.NextCheckAt != end.Add(time.Minute).Format(time.RFC3339Nano)) {
				t.Fatalf("timely positive reply should persist its cooldown: %+v", wait)
			}
			if tc.offset > 0 && (wait.Outcome != "reply_deadline_passed" || wait.DeadlineAt != stamp) {
				t.Fatalf("overdue reply must not extend the deadline: %+v", wait)
			}
		})
	}
}

func TestHostedReplyCooldownWithNoFullCallSlotSettlesAtDeadline(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gap      time.Duration
		wantHold bool
	}{
		{"just under call timeout", HostedReplyCallTimeout - time.Nanosecond, true},
		{"at deadline", 0, true},
		{"exact call timeout", HostedReplyCallTimeout, false},
		{"strictly later floor retains extension", -time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAttemptFixture(t)
			f.configure(t, attemptProject, "test-capability", 0, false)
			o := f.enqueue(t, attemptProject, "floor-wait", "hosted", 2, 1)
			a := f.start(t, attemptProject, o)
			if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", HostedReplyWaitReason, ""); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().UTC().Truncate(time.Second).Add(2 * time.Minute)
			now := deadline.Add(-time.Minute)
			e, err := New(f.store, attemptCapabilities, WithExecutionClock(func() time.Time { return now }))
			if err != nil {
				t.Fatal(err)
			}
			stamp := deadline.Format(time.RFC3339Nano)
			if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO review_hosted_reply_waits
				(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,updated_at)
				SELECT id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'waiting',0,?,?,? FROM review_operations WHERE id=?`, stamp, stamp, stamp, o.ID); err != nil {
				t.Fatal(err)
			}
			floor := deadline.Add(-tc.gap)
			wait, err := e.RecordHostedReplyCheck(t.Context(), HostedReplyCheck{OperationID: o.ID, ProjectID: attemptProject, PullNumber: 2, HeadSHA: strings.Repeat("a", 40)}, HostedReplyObservation{Open: true, CurrentHeadSHA: strings.Repeat("a", 40), Replied: true, RetryNotBefore: floor})
			if err != nil || wait.State != "waiting" || wait.Checks != 1 || wait.ReplacementOperationID != "" {
				t.Fatalf("recorded wait=%+v err=%v", wait, err)
			}
			wantNext, wantEnd, wantOutcome := floor, deadline, ""
			if tc.wantHold {
				wantNext, wantOutcome = deadline, HostedReplyCooldownElapsed
			}
			if tc.gap < 0 {
				wantEnd = floor.Add(time.Minute)
			}
			if wait.NextCheckAt != wantNext.Format(time.RFC3339Nano) || wait.DeadlineAt != wantEnd.Format(time.RFC3339Nano) || wait.Outcome != wantOutcome {
				t.Fatalf("scheduled wait=%+v; want %v %v %s", wait, wantNext, wantEnd, wantOutcome)
			}
			if !tc.wantHold {
				return
			}
			for _, elapsed := range []bool{false, true, true} {
				now = deadline
				if !elapsed {
					now = now.Add(-time.Nanosecond)
				}
				due, err := e.DueHostedReplyChecks(t.Context(), "test-capability")
				if err != nil || len(due) != 0 {
					t.Fatalf("dispatch=%+v err=%v", due, err)
				}
				var state, outcome, replacement, updated string
				if err := f.store.DB().QueryRowContext(t.Context(), `SELECT state,outcome,replacement_operation_id,updated_at FROM review_hosted_reply_waits WHERE operation_id=?`, o.ID).Scan(&state, &outcome, &replacement, &updated); err != nil {
					t.Fatal(err)
				}
				want := "waiting"
				if elapsed {
					want = "expired"
				}
				if state != want || outcome != HostedReplyCooldownElapsed || replacement != "" || (elapsed && updated != stamp) {
					t.Fatalf("state=%q outcome=%q replacement=%q updated=%q; want %q", state, outcome, replacement, updated, want)
				}
			}
		})
	}
}
