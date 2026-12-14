package reviewexec

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"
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

func TestHostedUnreadGuidanceReflectsCaptureRelease(t *testing.T) {
	if got := hostedUnreadGuidance(false); got != hostedUnreadNextAction {
		t.Fatalf("unreleased guidance changed: %q", got)
	}
	if got := hostedUnreadGuidance(true); got != "The capture hold was already released. No release action is needed." {
		t.Fatalf("released guidance = %q", got)
	}
}

func TestUnreadHostedReleaseReceiptMatchesRetainedRead(t *testing.T) {
	f, attempt, observation := hostedObservationFixture(t)
	ctx := t.Context()
	if _, err := f.e.RecordHostedObservation(ctx, attempt.ProjectID, attempt.ID, observation); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ state, reason, comment string }{
		{"active", "trigger_recorded", "101"},
		{"uncertain", "hosted_finished_inventory_unproven", ""},
		{"failed", HostedFinishedIncompleteReason, ""},
	} {
		var err error
		attempt, err = f.e.Advance(ctx, attempt.ProjectID, attempt.ID, attempt.Revision, step.state, step.reason, step.comment)
		if err != nil {
			t.Fatal(err)
		}
	}
	f.e.hostedUnreadReader = func(_ context.Context, _ *Engine, project, id string) ([]HostedUnreadComment, error) {
		if project != attempt.ProjectID || id != attempt.ID {
			t.Fatal("unread reader did not select the exact retained attempt")
		}
		return []HostedUnreadComment{{Kind: "inline", CommentID: 5, Path: "a.go", Line: 3, Body: "synthetic retained comment"}}, nil
	}
	scope := f.scope(t, attempt.ProjectID, f.admin, false)
	before, err := f.e.ReadUnreadHosted(ctx, scope, attempt.ID)
	if err != nil || before.Released || before.ReleaseReason != "" || len(before.Comments) != 1 {
		t.Fatalf("expected an ordinary held review: %+v, %v", before, err)
	}
	const reason = "Read retained review independently"
	const key = "release-and-read-ordinary"
	path := "/api/v1/projects/" + attempt.ProjectID + "/reviews/attempts/" + attempt.ID + "/unread-release"
	body := encoded(hostedUnreadReleaseRequest{ExpectedRevision: attempt.Revision, OperationID: attempt.OperationID, Reason: reason})
	response := f.request(http.MethodPost, path, f.admin, key, body)
	var receipt hostedUnreadReleaseReceipt
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &receipt) != nil ||
		receipt.AttemptID != attempt.ID || receipt.OperationID != attempt.OperationID || receipt.Revision != attempt.Revision ||
		receipt.State != "released" || receipt.Reason != reason {
		t.Fatalf("ordinary release did not return the exact receipt: HTTP %d, %+v", response.Code, receipt)
	}
	if _, err := time.Parse(time.RFC3339Nano, receipt.ReleasedAt); err != nil {
		t.Fatal("release receipt lacks its retained timestamp", err)
	}

	want := before
	want.Released, want.ReleaseReason, want.NextAction = true, reason, hostedUnreadGuidance(true)
	got, err := f.e.ReadUnreadHosted(ctx, scope, attempt.ID)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("release receipt did not match the subsequent retained read: %+v, %v", got, err)
	}
	replay := f.request(http.MethodPost, path, f.admin, key, body)
	if replay.Code != http.StatusOK || replay.Body.String() != response.Body.String() {
		t.Fatalf("exact same-key release did not replay the original receipt: HTTP %d", replay.Code)
	}
}
