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
	var asked string
	f.e.hostedUnreadReader = func(_ context.Context, _ *Engine, project, attempt string) ([]HostedUnreadComment, error) {
		asked = attempt
		return []HostedUnreadComment{{Kind: "inline", CommentID: 5, Path: "a.go", Line: 3, Body: "raw"}}, nil
	}
	_, err := f.e.ReadUnreadHosted(t.Context(), scope, first.ID)
	attemptCode(t, err, "hosted_unread_unavailable")
	if asked != "" {
		t.Fatal("the unread reader was called for an unfinished review")
	}
	admissionSQL(t, f, `UPDATE review_execution_attempts SET state='failed' WHERE id=?`, first.ID)
	admissionSQL(t, f, `UPDATE review_operations SET state='failed', reason=? WHERE id=?`, HostedFinishedIncompleteReason, first.OperationID)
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

func TestHostedUnreadGuidanceReflectsCaptureRelease(t *testing.T) {
	if got := hostedUnreadGuidance(false); got != hostedUnreadNextAction {
		t.Fatalf("unreleased guidance changed: %q", got)
	}
	if got := hostedUnreadGuidance(true); got != "The capture hold was already released. No release action is needed." {
		t.Fatalf("released guidance = %q", got)
	}
}
