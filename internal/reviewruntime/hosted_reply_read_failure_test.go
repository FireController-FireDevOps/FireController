package reviewruntime

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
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

type rateLimitedHostedReplyHistory struct {
	HostedProvider
	calls int
	retry reviewprovider.RetryTimingEvidence
}

func (p *rateLimitedHostedReplyHistory) IssueComments(context.Context, string, int64) ([]reviewprovider.IssueComment, error) {
	p.calls++
	return nil, &reviewprovider.Error{Code: "provider_rate_limited", Message: "Synthetic provider retry floor.", Status: http.StatusTooManyRequests, RetryTiming: p.retry}
}

func TestHostedReplySourceFailurePreservesProvenRetryFloor(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		deadline, floor        time.Duration
		wantState, wantOutcome string
	}{
		{"within_window", 90 * time.Minute, time.Hour, "waiting", ""},
		{"past_window", 10 * time.Minute, time.Hour, "expired", "source_read_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHostedDriverFixture(t)
			op := holdReplyPending(t, f)
			f.hosted.checkReplyWaits(t.Context())
			now := time.Now().UTC()
			end := now.Add(tc.deadline).Format(time.RFC3339Nano)
			if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_hosted_reply_waits SET deadline_at=? WHERE operation_id=?`, end, op.ID); err != nil {
				t.Fatal(err)
			}
			floor := now.Add(tc.floor)
			provider := &rateLimitedHostedReplyHistory{HostedProvider: f.hosted.provider, retry: reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: now, NotBefore: floor}}
			f.hosted.provider = provider
			makeReplyCheckDue(t, f, op.ID)
			f.hosted.checkReplyWaits(t.Context())
			state, _, replacement, outcome := replyWaitRow(t, f, op.ID)
			if state != tc.wantState || outcome != tc.wantOutcome || replacement != "" {
				t.Fatalf("state=%s outcome=%s replacement=%s", state, outcome, replacement)
			}
			var next, retainedDeadline string
			if err := f.store.DB().QueryRowContext(t.Context(), `SELECT next_check_at,deadline_at FROM review_hosted_reply_waits WHERE operation_id=?`, op.ID).Scan(&next, &retainedDeadline); err != nil {
				t.Fatal(err)
			}
			if retainedDeadline != end || state == "waiting" && next != floor.Format(time.RFC3339Nano) {
				t.Fatalf("persisted next=%s deadline=%s, want floor=%s with original deadline", next, retainedDeadline, floor)
			}
			f.hosted.checkReplyWaits(t.Context())
			if provider.calls != 1 {
				t.Fatalf("made %d reads before provider floor", provider.calls)
			}
		})
	}
}
