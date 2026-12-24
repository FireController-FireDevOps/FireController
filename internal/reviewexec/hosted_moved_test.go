package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func movedHostedFixture(t *testing.T) (*attemptFixture, Attempt) {
	t.Helper()
	f, a := completionNoticeStartedFixture(t, "hosted")
	anchor := attemptAnchor(attemptProject, 2)
	intent, err := reviewprovider.HostedTriggerBody(reviewprovider.HostedTriggerIntent{OperationID: a.OperationID, AttemptID: a.ID, HeadSHA: anchor.CandidateSHA})
	if err != nil {
		t.Fatal(err)
	}
	if a, err = f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, anchor, intent); err != nil {
		t.Fatal(err)
	}
	if a, err = f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "active", "trigger_recorded", "101"); err != nil {
		t.Fatal(err)
	}
	return f, a
}

// A review lost to a push or base change frees its lane, tells the agent once
// and asks again only as far as the ordinary limits allow.
func TestLostHostedReviewAsksAgainWithinLimitsAndTellsTheAgentOnce(t *testing.T) {
	pushed := strings.Repeat("7", 40)
	same := strings.Repeat("a", 40)
	for name, tc := range map[string]struct {
		move   HostedMove
		reason string
		close  bool
		queued int
		notice []string
	}{
		"push":           {move: HostedMove{pushed, "main", "open"}, queued: 1, notice: []string{"its commit changed", "wasted a CodeRabbit review", "used no round", "has asked for the review again"}},
		"base change":    {move: HostedMove{same, "other", "open"}, queued: 1, notice: []string{"its base branch changed", "has asked for the review again"}},
		"both":           {move: HostedMove{pushed, "other", "open"}, queued: 1, notice: []string{"its commit and base branch changed"}},
		"lane closed":    {move: HostedMove{pushed, "main", "open"}, close: true, notice: []string{"not asked for again: Hosted reviews are closed"}},
		"PR closed":      {move: HostedMove{pushed, "main", "closed"}},
		"another result": {move: HostedMove{same, "other", "open"}, reason: HostedComparisonChangedReason, notice: []string{"doesn't match this request", "Handle those findings first"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := movedHostedFixture(t)
			if tc.reason == "" {
				tc.reason = HostedSupersededReason
			}
			if tc.close {
				zero := int64(0)
				if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "close-lost", 2, "hosted", RoundControlRequest{ExpectedRevision: &zero, Action: "close"}); err != nil {
					t.Fatal(err)
				}
			}
			before := completionNoticeCount(t, f)
			got, err := f.e.SettleHostedMoved(t.Context(), a, tc.reason, a.ExternalID, tc.move)
			if err != nil || got.State != "failed" {
				t.Fatal(got, err)
			}
			if _, err = f.e.SettleHostedMoved(t.Context(), a, tc.reason, a.ExternalID, tc.move); err == nil {
				t.Fatal("a settled review was settled again")
			}
			if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`) != 0 || attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE id=? AND state='failed' AND reason=?`, a.OperationID, tc.reason) != 1 {
				t.Fatal("the lost review kept its lane")
			}
			if n := attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE state='queued' AND worker_id='requester' AND head_sha=?`, tc.move.HeadSHA); n != tc.queued {
				t.Fatalf("queued again %d times, want %d", n, tc.queued)
			}
			if tc.notice == nil {
				if completionNoticeCount(t, f) != before {
					t.Fatal("a closed PR sent a notice")
				}
				return
			}
			var body string
			if err = f.store.DB().QueryRow(`SELECT body FROM inbox_messages WHERE origin_kind='controller' AND recipient_worker_id='requester' AND body LIKE 'Hosted review lost for PR #2.%'`).Scan(&body); err != nil || completionNoticeCount(t, f) != before+1 {
				t.Fatal("the agent wasn't told exactly once", err)
			}
			for _, text := range tc.notice {
				if !strings.Contains(body, text) {
					t.Fatalf("notice lacks %q: %s", text, body)
				}
			}
		})
	}
	f, a := movedHostedFixture(t)
	if _, err := f.e.SettleHostedMoved(t.Context(), a, HostedSupersededReason, a.ExternalID, HostedMove{same, "main", "open"}); err == nil {
		t.Fatal("an unmoved PR lost its review")
	}
}

// Automatic scheduling owns its own next request, so settling files none.
func TestLostAutomaticHostedReviewLeavesTheNextRequestToScheduling(t *testing.T) {
	f := schedulingFixtureWithQueue(t, []int64{2})
	schedulingEnable(t, f, 0, true)
	schedulingGenerate(t, f, true)
	selectionNext(t, f, &refreshTestReader{})
	id := selectionRead(t, f, schedulingLatest(t, f).ID).OperationID
	if id == "" {
		t.Fatal("no automatic request")
	}
	hold := func() string {
		t.Helper()
		var held string
		if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			o, err := readOperationBase(ctx, tx, attemptProject, id)
			if err != nil {
				return err
			}
			refiled, err := f.e.followHostedMove(ctx, tx, o, attemptAnchor(attemptProject, 2), HostedSupersededReason, HostedMove{strings.Repeat("7", 40), "main", "open"})
			if err != nil || refiled {
				t.Fatal("settling filed an automatic request itself", refiled, err)
			}
			held, err = automaticHostedHold(ctx, tx, attemptProject, 2)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if got := hold(); got != "" {
		t.Fatal("an open automatic lane reads as held", got)
	}
	schedulingPause(t, f, 2, 0, true)
	if got := hold(); got != "pull_scheduling_paused" {
		t.Fatal(got)
	}
	schedulingEnable(t, f, 1, false)
	if got := hold(); got != "automatic_reviews_off" {
		t.Fatal(got)
	}
}
