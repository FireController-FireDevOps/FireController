package reviewexec

import (
	"context"
	"testing"
)

// A finished Hosted review FireController couldn't read is shown with its
// round, head and raw comments; any other operation is refused.
func TestReadUnreadHostedShowsTheRawReview(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	first := f.start(t, attemptProject, f.enqueue(t, attemptProject, "hosted-unread-read", "hosted", 2, 1))
	scope := f.scope(t, attemptProject, f.admin, false)
	if _, err := f.e.ReadUnreadHosted(t.Context(), scope, first.ID); err == nil {
		t.Fatal("an active review was shown as unread")
	}
	admissionSQL(t, f, `UPDATE review_execution_attempts SET state='failed' WHERE id=?`, first.ID)
	admissionSQL(t, f, `UPDATE review_operations SET state='failed', reason=? WHERE id=?`, HostedFinishedIncompleteReason, first.OperationID)
	var asked string
	f.e.hostedUnreadReader = func(_ context.Context, _ *Engine, project, attempt string) ([]HostedUnreadComment, error) {
		asked = attempt
		return []HostedUnreadComment{{Kind: "inline", CommentID: 5, Path: "a.go", Line: 3, Body: "raw"}}, nil
	}
	got, err := f.e.ReadUnreadHosted(t.Context(), scope, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if asked != first.ID || got.Status != "couldnt_read" || got.OperationID != first.OperationID || got.PullNumber != 2 || got.Round != 1 || got.Released || len(got.Comments) != 1 || got.Comments[0].Body != "raw" || got.NextAction == "" {
		t.Fatalf("unread view = %+v", got)
	}
	admissionSQL(t, f, `INSERT INTO review_hosted_unread_releases(attempt_id,project_id,operation_id,reason,actor_id,released_at) VALUES(?,?,?,?,?,?)`, first.ID, attemptProject, first.OperationID, "Recorded by hand as review_run_x.", "principal_test", stamp())
	got, err = f.e.ReadUnreadHosted(t.Context(), scope, first.ID)
	if err != nil || !got.Released || got.ReleaseReason != "Recorded by hand as review_run_x." {
		t.Fatalf("released view = %+v, %v", got, err)
	}
}

func TestReadUnreadHostedRoundsUseTimestampThenOperationID(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	makeFinished := func(key, created string) Attempt {
		t.Helper()
		a := f.start(t, attemptProject, f.enqueue(t, attemptProject, key, "hosted", 2, 1))
		admissionSQL(t, f, `UPDATE review_execution_attempts SET state='failed' WHERE id=?`, a.ID)
		admissionSQL(t, f, `UPDATE review_operations SET state='failed', reason=?, created_at=? WHERE id=?`, HostedFinishedIncompleteReason, created, a.OperationID)
		// This fixture seeds a historical terminal attempt, not a live reservation.
		admissionSQL(t, f, `DELETE FROM review_execution_reservations WHERE attempt_id=?`, a.ID)
		return a
	}

	first := makeFinished("short-fraction", "2026-12-01T12:00:00.1Z")
	second := makeFinished("longer-fraction", "2026-12-01T12:00:00.11Z")
	tied := makeFinished("equal-fraction", "2026-12-01T12:00:00.11Z")
	if second.OperationID > tied.OperationID {
		second, tied = tied, second
	}

	f.e.hostedUnreadReader = func(context.Context, *Engine, string, string) ([]HostedUnreadComment, error) {
		return nil, nil
	}
	scope := f.scope(t, attemptProject, f.admin, false)
	for i, attempt := range []Attempt{first, second, tied} {
		got, err := f.e.ReadUnreadHosted(t.Context(), scope, attempt.ID)
		if err != nil || got.OperationID != attempt.OperationID || got.Round != int64(i+1) {
			t.Fatalf("operation %s: round=%d, want %d (err %v)", attempt.OperationID, got.Round, i+1, err)
		}
	}
}
