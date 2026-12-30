package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestHostedReplyReadFailureHoldDoesNotBlockOtherHeadsOrPulls(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	o := f.enqueue(t, attemptProject, "source-failure-wait", "hosted", 2, 1)
	a := f.start(t, attemptProject, o)
	if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "held", HostedReplyWaitReason, ""); err != nil {
		t.Fatal(err)
	}
	var head string
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT head_sha FROM review_operations WHERE id=?", o.ID).Scan(&head); err != nil {
		t.Fatal(err)
	}
	otherHead := strings.Repeat("f", 40)
	if otherHead == head {
		otherHead = strings.Repeat("e", 40)
	}
	now := time.Now().UTC()
	deadline, floor := now.Add(time.Minute), now.Add(time.Hour)
	if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO review_hosted_reply_waits
		(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,updated_at)
		SELECT id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'waiting',0,?,?,? FROM review_operations WHERE id=?`,
		now.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), o.ID); err != nil {
		t.Fatal(err)
	}
	seen := HostedReplyObservation{SourceReadFailed: true, SourceRetryNotBefore: floor,
		Open: true, CurrentHeadSHA: head, Replied: true} // source failure overrides every affirmative field
	got, err := f.e.RecordHostedReplyCheck(t.Context(), HostedReplyCheck{ProjectID: attemptProject, OperationID: o.ID, HeadSHA: head}, seen)
	if err != nil || got.State != "expired" || got.Outcome != HostedReplySourceReadFailed || got.ReplacementOperationID != "" ||
		got.NextCheckAt != floor.Format(time.RFC3339Nano) || got.DeadlineAt != deadline.Format(time.RFC3339Nano) {
		t.Fatalf("verified floor must end bounded polling, not unlock or extend it: %+v %v", got, err)
	}
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if err := requireNoHostedReplyWait(ctx, tx, attemptProject, 2, head); err == nil {
			t.Fatal("same head lost guard")
		}
		for _, probe := range []struct {
			pull int64
			head string
		}{{2, otherHead}, {3, head}} {
			if err := requireNoHostedReplyWait(ctx, tx, attemptProject, probe.pull, probe.head); err != nil {
				t.Fatalf("unrelated comparison blocked: %v", err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkNotice := func(want int) {
		t.Helper()
		if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			notices, err := unansweredHostedPulls(ctx, tx, now)
			if err == nil && len(notices) != want {
				t.Fatalf("got %d unanswered notices, want %d", len(notices), want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	checkNotice(1)
	seedOpenPull(t, f, attemptProject, 2, head, "main")
	checkNotice(1)
	seedOpenPull(t, f, attemptProject, 2, otherHead, "main")
	checkNotice(0)
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		current, err := readOperationBase(ctx, tx, attemptProject, o.ID)
		if err != nil {
			return err
		}
		_, err = f.e.abandonHostedReplyWait(ctx, tx, core.Scope{ProjectID: attemptProject}, current)
		var held *core.Error
		if !errors.As(err, &held) || held.Code != "hosted_allowance_reply_waiting" || held.Details.(map[string]string)["retry_not_before"] != floor.Format(time.RFC3339Nano) {
			t.Fatalf("explicit abandon ignored the future proven floor: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
