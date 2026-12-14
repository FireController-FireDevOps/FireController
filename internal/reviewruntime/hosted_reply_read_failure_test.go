package reviewruntime

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/reviewprovider"
)

type unavailableHostedReplyHistory struct {
	HostedProvider
}

func (unavailableHostedReplyHistory) IssueComments(context.Context, string, int64) ([]reviewprovider.IssueComment, error) {
	return nil, &reviewprovider.Error{Code: "source_unavailable", Message: "Synthetic comment source temporarily unavailable.", Status: http.StatusServiceUnavailable}
}

func TestHostedReplySourceFailureBacksOffAndNeverReasks(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	f.hosted.checkReplyWaits(t.Context())
	f.hosted.provider = unavailableHostedReplyHistory{f.hosted.provider}
	var deadline string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT deadline_at FROM review_hosted_reply_waits WHERE operation_id=?`, op.ID).Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	if state, checks, replacement, outcome := replyWaitRow(t, f, op.ID); state != "waiting" || checks != 1 || replacement != "" || outcome != "" {
		t.Fatalf("pre-deadline read failure: state=%s checks=%d replacement=%q outcome=%q", state, checks, replacement, outcome)
	}
	var next, retainedDeadline string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT next_check_at,deadline_at FROM review_hosted_reply_waits WHERE operation_id=?`, op.ID).Scan(&next, &retainedDeadline); err != nil {
		t.Fatal(err)
	}
	nextAt, nextErr := time.Parse(time.RFC3339Nano, next)
	end, endErr := time.Parse(time.RFC3339Nano, retainedDeadline)
	if nextErr != nil || endErr != nil || retainedDeadline != deadline || nextAt.After(end) || !nextAt.After(time.Now()) {
		t.Fatalf("read failure changed or skipped bounded backoff: next=%s deadline=%s original=%s", next, retainedDeadline, deadline)
	}

	// Bring the same ordinary final check due without sleeping.
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_hosted_reply_waits SET deadline_at=? WHERE operation_id=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), op.ID); err != nil {
		t.Fatal(err)
	}
	makeReplyCheckDue(t, f, op.ID)
	beforeQueries, beforeReviews := f.provider.queries, f.provider.reviews
	f.hosted.checkReplyWaits(t.Context())
	if state, checks, replacement, outcome := replyWaitRow(t, f, op.ID); state != "expired" || checks != 1 || replacement != "" || outcome != "source_read_failed" {
		t.Fatalf("final read failure: state=%s checks=%d replacement=%q outcome=%q", state, checks, replacement, outcome)
	}
	if f.provider.queries != beforeQueries || f.provider.reviews != beforeReviews {
		t.Fatal("comment read failure retriggered provider work")
	}
}
