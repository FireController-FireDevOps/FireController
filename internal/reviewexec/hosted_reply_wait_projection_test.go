package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestHostedReplyWaitProjectionOrdersEqualCreationByID(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	if err := EnsureRetainedReviewSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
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
}
