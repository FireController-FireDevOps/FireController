package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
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

func TestHostedReplyWaitHealthyProjectionSerializesOnlyReadMetadata(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	op := f.enqueue(t, attemptProject, "healthy-wait-metadata", "hosted", 2, 1)
	attempt := f.start(t, attemptProject, op)
	if _, err := f.e.Advance(t.Context(), attemptProject, attempt.ID, attempt.Revision, "held", HostedReplyWaitReason, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	next, deadline := now.Add(30*time.Minute).Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano)
	// The last backoff step repeats; a counter beyond the schedule length is ordinary.
	checks := int64(len(hostedReplyWaitSchedule) + 1)
	if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO review_hosted_reply_waits
		(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,updated_at)
		SELECT id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'waiting',?,?,?,? FROM review_operations WHERE id=?`,
		checks, next, deadline, now.Format(time.RFC3339Nano), op.ID); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]json.RawMessage {
		t.Helper()
		var wait *HostedReplyWait
		if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			wait, err = readChannelHostedReplyWait(ctx, tx, attemptProject, 2)
			return err
		}); err != nil || wait == nil {
			t.Fatalf("read ordinary Hosted reply wait: %+v %v", wait, err)
		}
		raw, err := json.Marshal(wait)
		if err != nil || len(raw) > 512 {
			t.Fatalf("ordinary reply-wait metadata must stay compact: %d bytes, %v", len(raw), err)
		}
		var metadata map[string]json.RawMessage
		if err := json.Unmarshal(raw, &metadata); err != nil {
			t.Fatal(err)
		}
		return metadata
	}
	assertMetadata := func(got map[string]json.RawMessage, want map[string]any) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("unexpected metadata fields: %v", got)
		}
		for name, value := range want {
			encoded, err := json.Marshal(value)
			if err != nil || string(got[name]) != string(encoded) {
				t.Fatalf("metadata %s = %s, want %s", name, got[name], encoded)
			}
		}
	}
	common := map[string]any{
		"operation_id": op.ID, "attempt_id": attempt.ID, "state": "waiting",
		"checks": checks, "next_check_at": next, "deadline_at": deadline,
	}
	assertMetadata(read(), common)

	// A terminal row can retain its old schedule internally but has no next
	// check in the read model. No provider call or replay is needed to inspect it.
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_hosted_reply_waits
		SET state='expired',outcome=?,updated_at=? WHERE operation_id=?`,
		HostedReplySourceReadFailed, deadline, op.ID); err != nil {
		t.Fatal(err)
	}
	common["state"] = "expired"
	common["outcome"] = HostedReplySourceReadFailed
	delete(common, "next_check_at")
	assertMetadata(read(), common)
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

func TestHostedReplyWaitExpiredReplacementCapacitySettlement(t *testing.T) {
	for _, kind := range []string{"capacity", "storage failure", "ordinary replacement"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := newAttemptFixture(t)
			f.configure(t, attemptProject, "test-capability", 0, false)
			markHeld := func(key string, pull int64) string {
				t.Helper()
				o := f.enqueue(t, attemptProject, key, "hosted", pull, 1)
				a := f.start(t, attemptProject, o)
				if _, err := f.e.Advance(ctx, attemptProject, a.ID, a.Revision, "held", HostedReplyWaitReason, ""); err != nil {
					t.Fatal(err)
				}
				return o.ID
			}
			other := markHeld("unrelated-hosted-expiry", 4)
			// Enqueueing #2 normally adopts pending holds. Reset the unrelated
			// fixture row so replacement admission must adopt it again.
			op := markHeld("terminal-hosted-expiry", 2)
			admissionSQL(t, f, `DELETE FROM review_hosted_reply_waits WHERE operation_id=?`, other)
			now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
			e, err := New(f.store, attemptCapabilities, WithExecutionClock(func() time.Time { return now }))
			if err != nil {
				t.Fatal(err)
			}
			at := now.Format(time.RFC3339Nano)
			admissionSQL(t, f, `INSERT INTO review_hosted_reply_waits
				(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,updated_at)
				SELECT id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'waiting',0,?,?,? FROM review_operations WHERE id=?`, at, at, at, op)
			switch kind {
			case "capacity":
				// Reuse this ordinary fixture's configured worker rather than
				// the run-selection fixture's differently named worker.
				admissionSQL(t, f, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?)
					INSERT INTO review_operations(id,project_id,actor_id,worker_id,configuration_revision,policy_revision,capability_fingerprint,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at)
					SELECT 'expired-wait-capacity-'||n.x,o.project_id,o.actor_id,o.worker_id,o.configuration_revision,o.policy_revision,o.capability_fingerprint,4,'hosted',o.head_sha,'queued',1,'','',?,?
					FROM n, review_operations o WHERE o.id=?`, requestProjectCapacity, at, at, op)
			case "storage failure":
				admissionSQL(t, f, `CREATE TRIGGER test_expired_reply_storage BEFORE INSERT ON review_hosted_reply_waits
					WHEN NEW.pull_number=4 BEGIN SELECT RAISE(ABORT, 'synthetic adoption storage failure'); END`)
			}
			waitCount := func() int {
				return attemptCount(t, f.store, `SELECT count(*) FROM review_hosted_reply_waits WHERE operation_id=?`, other)
			}
			replacementCount := func() int {
				return attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE project_id=? AND pull_number=2 AND id<>?`, attemptProject, op)
			}
			if waitCount() != 0 || replacementCount() != 0 {
				t.Fatal("fixture did not begin with an unadopted hold and no replacement")
			}

			head := strings.Repeat("a", 40)
			result, err := e.RecordHostedReplyCheck(ctx, HostedReplyCheck{OperationID: op, ProjectID: attemptProject, PullNumber: 2, HeadSHA: head},
				HostedReplyObservation{Open: true, CurrentHeadSHA: head})
			var state, outcome, replacement string
			if readErr := f.store.DB().QueryRowContext(ctx, `SELECT state,outcome,replacement_operation_id FROM review_hosted_reply_waits WHERE operation_id=?`, op).Scan(&state, &outcome, &replacement); readErr != nil {
				t.Fatal(readErr)
			}
			switch kind {
			case "capacity":
				if err != nil || state != "expired" || outcome != HostedReplyReplacementRequestCapacity || replacement != "" ||
					result.State != state || result.Outcome != outcome || result.ReplacementOperationID != "" || waitCount() != 0 || replacementCount() != 0 {
					t.Fatalf("capacity did not retain only terminal expiry: result=%+v err=%v row=(%q,%q,%q)", result, err, state, outcome, replacement)
				}
				due, err := e.DueHostedReplyChecks(ctx, "test-capability")
				if err != nil || slices.ContainsFunc(due, func(check HostedReplyCheck) bool { return check.OperationID == op }) {
					t.Fatalf("terminal expiry reentered automatic polling: %+v (%v)", due, err)
				}
			case "storage failure":
				attemptCode(t, err, "storage_unavailable")
				if state != "waiting" ||
					outcome != "" || replacement != "" || waitCount() != 0 || replacementCount() != 0 {
					t.Fatalf("storage failure did not roll back expiry: err=%v row=(%q,%q,%q)", err, state, outcome, replacement)
				}
			case "ordinary replacement":
				if err != nil || state != "expired" || outcome != hostedReplyReasked || replacement == "" ||
					result.ReplacementOperationID != replacement || waitCount() != 1 || replacementCount() != 1 {
					t.Fatalf("ordinary replacement changed: result=%+v err=%v row=(%q,%q,%q)", result, err, state, outcome, replacement)
				}
			}
		})
	}
}

func TestHostedReplyWaitSurvivesQueryReadError(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	op := f.enqueue(t, attemptProject, "query-read-failure", "hosted", 2, 1)
	a := f.start(t, attemptProject, op)
	if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", HostedReplyWaitReason, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	admissionSQL(t, f, `INSERT INTO review_hosted_reply_waits
 (operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,updated_at)
 SELECT id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'waiting',0,?,?,? FROM review_operations WHERE id=?`,
		now.Add(-time.Minute).Format(time.RFC3339Nano), now.Add(time.Minute).Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), op.ID)
	// A failed SQL read is distinct from a successful read finding no query.
	admissionSQL(t, f, "ALTER TABLE review_hosted_allowance_queries RENAME TO hidden_queries")
	if _, err := f.e.DueHostedReplyChecks(t.Context(), "test-capability"); err == nil {
		t.Error("query read failure was hidden")
	}
	state := func() string {
		var s string
		if err := f.store.DB().QueryRow("SELECT state FROM review_hosted_reply_waits WHERE operation_id=?", op.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := state(); s != "waiting" {
		t.Fatalf("lost wait on failed read: %s", s)
	}
	admissionSQL(t, f, "ALTER TABLE hidden_queries RENAME TO review_hosted_allowance_queries")
	if _, err := f.e.DueHostedReplyChecks(t.Context(), "test-capability"); err != nil || state() != "expired" {
		t.Fatalf("missing query state=%s err=%v", state(), err)
	}
}
