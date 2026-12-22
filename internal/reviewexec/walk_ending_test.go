package reviewexec

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// walkEndCase is one way an automatic walk can end.
type walkEndCase struct {
	name string
	end  func(*testing.T, *turnFixture, Run)
}

// walkEndCases is the full list. Add every new way to end a walk here.
func walkEndCases() []walkEndCase {
	write := func(t *testing.T, f *turnFixture, do func(context.Context, *sql.Tx) error) {
		t.Helper()
		if err := f.store.BackgroundWrite(t.Context(), do); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(t *testing.T, f *turnFixture, r Run) Run {
		t.Helper()
		write(t, f, func(ctx context.Context, tx *sql.Tx) error { return updateRun(ctx, tx, r, "selecting", "", "") })
		return selectionRead(t, f.attemptFixture, r.ID)
	}
	finish := func(state, reason string) func(*testing.T, *turnFixture, Run) {
		return func(t *testing.T, f *turnFixture, r Run) {
			t.Helper()
			choice := runChoice{state: state, reason: reason, automaticBasisRevision: 1}
			if state == "held" {
				choice.sourceReason = reason // as given, without judging it again
			}
			if _, err := f.e.finishRunChoice(t.Context(), claim(t, f, r), 801, nil, choice); err != nil {
				t.Fatal(err)
			}
			if got := selectionRead(t, f.attemptFixture, r.ID); got.State != state || state == "held" && got.Reason != reason {
				t.Fatal("wrong end", got)
			}
		}
	}
	cases := []walkEndCase{
		{name: "restart", end: func(t *testing.T, f *turnFixture, r Run) {
			claim(t, f, r)
			if err := f.e.RecoverReviewRuns(t.Context()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "overtaken", end: func(t *testing.T, f *turnFixture, r Run) {
			choice := runChoice{state: "empty", reason: "queue_complete", automaticBasisRevision: 1, orderedQueue: []int64{4, 2}}
			if _, err := f.e.finishRunChoice(t.Context(), claim(t, f, r), 801, nil, choice); err != nil {
				t.Fatal(err)
			}
			if got := selectionRead(t, f.attemptFixture, r.ID); got.Reason != "selection_changed" {
				t.Fatal("not overtaken", got)
			}
		}},
		{name: "refused", end: func(t *testing.T, f *turnFixture, r Run) {
			if changed, err := f.e.holdRunLocalRefusal(t.Context(), claim(t, f, r)); err != nil || !changed {
				t.Fatal(changed, err)
			}
		}},
		{name: "restore", end: func(t *testing.T, f *turnFixture, _ Run) {
			write(t, f, func(ctx context.Context, tx *sql.Tx) error {
				_, err := AbandonReviewRuns(ctx, tx, time.Now())
				return err
			})
		}},
		{name: "empty", end: finish("empty", "queue_complete")},
		{name: "selected", end: func(t *testing.T, f *turnFixture, r Run) {
			selectionNext(t, f.attemptFixture, f.reader)
			got := selectionRead(t, f.attemptFixture, r.ID)
			if got.State != "selected" {
				t.Fatal("nothing selected", got)
			}
			// Its request then leaves the queue without a review.
			admissionSQL(t, f.attemptFixture, `UPDATE review_operations SET state='cancelled' WHERE id=?`, got.OperationID)
		}},
	}
	// The binding check refuses a walk when it is claimed or finished.
	for _, reason := range []string{"configuration_changed", "policy_changed", "authorization_changed", "automation_authorization_changed",
		"review_inflight", "source_reader_unavailable", "selection_superseded"} {
		cases = append(cases, walkEndCase{name: reason, end: func(t *testing.T, f *turnFixture, r Run) {
			write(t, f, func(ctx context.Context, tx *sql.Tx) error { return updateRun(ctx, tx, r, "held", reason, "") })
		}})
	}
	// Verdicts on the PRs, whose cause has gone since; retried GitHub and local
	// failures; a refusal of the request itself; and a reason nobody listed.
	for _, reason := range slices.Concat([]string{"source_obligations_pending", "routed_findings_pending", "external_hosted_pending", hostedCaptureAttentionHold,
		"review_evidence_pending", "pull_scheduling_paused", "project_file_limit", "automatic_intent_retained", "pull_not_open", "predecessor_unfinished",
		"pull_draft", "parent_moved", "parent_unavailable", "parent_identity_changed", "default_base_changed", "target_changed"},
		automaticSourceHoldReasons[:], []string{"source_unavailable", "observation_incomplete", "comparison_changed", "capability_unavailable", "a_new_reason"}) {
		cases = append(cases, walkEndCase{name: reason, end: finish("held", reason)})
	}
	for _, reason := range []string{"source_unauthorized", "source_not_found", "source_response_invalid",
		"repository_changed", "source_obligations_unavailable", "routed_findings_unavailable", "review_evidence_unavailable"} {
		cases = append(cases, walkEndCase{name: reason, end: finish("held", reason)})
	}
	for _, reason := range automaticSourceHoldReasons {
		cases = append(cases, walkEndCase{name: "used up " + reason, end: func(t *testing.T, f *turnFixture, r Run) {
			finish("held", reason)(t, f, r)
			admissionSQL(t, f.attemptFixture, `UPDATE review_selections SET revision=21 WHERE id=?`, r.ID)
		}})
	}
	return cases
}

// However a walk ends, and whatever the end before it was, a ready PR gets
// another walk by itself: nothing here files a request or changes a PR.
func TestEveryWalkEndingLeadsToAnotherWalk(t *testing.T) {
	cases := walkEndCases()
	pair := func(channel string, first, second walkEndCase) {
		t.Run(channel+"/"+first.name+"/"+second.name, func(t *testing.T) {
			f := newTurnFixture(t, channel, 2, 4, 6)
			// next plans a walk an age later and returns it; none is an empty run.
			next := func() Run {
				t.Helper()
				if r := schedulingLatest(t, f.attemptFixture); r.State == "queued" {
					return r
				}
				ageWalks(t, f, 40*time.Minute)
				f.now = time.Now()
				f.e.planNow.Store(true)
				if !f.plan(t) {
					return Run{}
				}
				return schedulingLatest(t, f.attemptFixture)
			}
			f.e.planNow.Store(true)
			if !f.plan(t) {
				t.Fatal("no first walk")
			}
			r := schedulingLatest(t, f.attemptFixture)
			first.end(t, f, r)
			again := next()
			if again.ID == "" {
				t.Fatal("no walk after the first end")
			}
			second.end(t, f, again)
			last := next()
			if last.ID == "" {
				t.Fatal("ready PRs are left without a walk")
			}
			selectionNext(t, f.attemptFixture, f.reader)
			if got := selectionRead(t, f.attemptFixture, last.ID); got.State != "selected" {
				t.Fatal("the next walk picked no ready PR", got)
			}
		})
	}
	// kinds stand for each way one end can affect the next: the same row resumed
	// or retried, and a new row after an interruption, a verdict or a pick.
	kinds := []string{"restart", "source_fetch_timeout", automaticLocalReadHold, "overtaken", "review_inflight", "project_file_limit", "selected"}
	for _, first := range cases {
		if !slices.Contains(kinds, first.name) {
			continue
		}
		resumed := first.name == "restart" || first.name == "source_fetch_timeout"
		for _, second := range cases {
			kind := slices.Contains(kinds, second.name)
			if resumed || kind {
				pair("hosted", first, second)
			}
			if resumed && kind {
				pair("cli", first, second)
			}
		}
	}
}

// ageWalks moves every walk and request into the past, in order.
func ageWalks(t *testing.T, f *turnFixture, by time.Duration) {
	t.Helper()
	rows, err := f.store.DB().Query(`SELECT 'review_selections',id,created_at,updated_at FROM review_selections UNION ALL SELECT 'review_operations',id,created_at,updated_at FROM review_operations`)
	if err != nil {
		t.Fatal(err)
	}
	var walks [][4]string
	for rows.Next() {
		var w [4]string
		if err := rows.Scan(&w[0], &w[1], &w[2], &w[3]); err != nil {
			t.Fatal(err)
		}
		walks = append(walks, w)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, w := range walks {
		for i := 2; i < 4; i++ {
			at, err := time.Parse(time.RFC3339Nano, w[i])
			if err != nil {
				t.Fatal(err)
			}
			w[i] = at.Add(-by).Format(time.RFC3339Nano)
		}
		admissionSQL(t, f.attemptFixture, `UPDATE `+w[0]+` SET created_at=?,updated_at=? WHERE id=?`, w[2], w[3], w[1])
	}
}

// A later request, even one cancelled at once, takes over a failed walk's own
// retries. The ready PRs then get a new walk instead of waiting for a change.
func TestSupersededWalkRetryLeadsToAnotherWalk(t *testing.T) {
	for _, channel := range []string{"hosted", "cli"} {
		for _, reason := range automaticSourceHoldReasons {
			t.Run(channel+"/"+reason, func(t *testing.T) {
				f := newTurnFixture(t, channel, 2, 4, 6)
				f.e.planNow.Store(true)
				if !f.plan(t) {
					t.Fatal("no first walk")
				}
				failed := schedulingLatest(t, f.attemptFixture)
				cases := walkEndCases()
				cases[slices.IndexFunc(cases, func(c walkEndCase) bool { return c.name == reason })].end(t, f, failed)
				later := f.ask(t, 6)
				admissionSQL(t, f.attemptFixture, `UPDATE review_operations SET state='cancelled' WHERE id=?`, later.ID)
				ageWalks(t, f, 31*time.Second)
				f.now = time.Now()
				f.e.planNow.Store(true)
				if !f.plan(t) {
					t.Fatal("ready PRs are left without a walk")
				}
				again := schedulingLatest(t, f.attemptFixture)
				if again.ID == failed.ID || again.State != "queued" {
					t.Fatal("no new walk", again)
				}
				// The new walk fails too: it has its own retries and brings no
				// further new walk on later passes.
				cases[slices.IndexFunc(cases, func(c walkEndCase) bool { return c.name == reason })].end(t, f, again)
				for range 3 {
					ageWalks(t, f, 5*time.Second)
					f.now = time.Now()
					f.e.planNow.Store(true)
					if f.plan(t) {
						t.Fatal("walked again at once")
					}
				}
			})
		}
	}
}

// The same with a real timeout and a real cancellation: only the untouched PR
// is asked for, and the cancelled one stays cancelled.
func TestCancelledRequestDoesNotStrandTheReadyFront(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	f.reader.repository = func(context.Context, int64) (reviewprovider.Repository, error) {
		return reviewprovider.Repository{}, context.DeadlineExceeded
	}
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("no first walk")
	}
	f.reader.repository = nil
	later := f.ask(t, 4)
	if _, err := f.e.ControlOperation(t.Context(), selectionScope(t, f.attemptFixture, attemptProject, f.writer, "write"), "cancel-later", later.ID, OperationControl{ExpectedRevision: 1, Action: "cancel"}); err != nil {
		t.Fatal(err)
	}
	ageWalks(t, f, 31*time.Second)
	f.now = time.Now()
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("the ready front is left without a walk")
	}
	if _, found := f.queued(t, 2); !found {
		t.Fatal("the front PR filed no request")
	}
	if _, found := f.queued(t, 4); found {
		t.Fatal("the cancelled request came back")
	}
}

// A GitHub limit holds the walk until the latest time GitHub gave, however
// often planning looks and across a restart, and then the ready PR is asked for.
func TestWalkWaitsForGitHubLimitThenContinues(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2, 4)
		reset := time.Now().Add(20 * time.Minute)
		reads := 0
		f.reader.repository = func(context.Context, int64) (reviewprovider.Repository, error) {
			reads++
			return reviewprovider.Repository{}, reviewprovider.RetainedGitHubRateLimit("limited", 1200, reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: time.Now(), NotBefore: reset})
		}
		f.e.planNow.Store(true)
		if !f.check(t) {
			t.Fatal("no first walk")
		}
		first := schedulingLatest(t, f.attemptFixture)
		if first.Reason != "source_rate_limited" {
			t.Fatal("not limited", first)
		}
		// A later answer with an earlier time does not shorten the wait.
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			return f.e.recordWalkFailure(ctx, tx, first.ID, attemptProject, reset.Add(-15*time.Minute))
		}); err != nil {
			t.Fatal(err)
		}
		restarted, err := New(f.store, attemptCapabilities)
		if err != nil {
			t.Fatal(err)
		}
		restarted.schedulingNow, restarted.attemptNow = f.e.schedulingNow, f.e.attemptNow
		restarted.queueSortingWrites, restarted.decisionHistory.inline = true, true
		restarted.publishAttempt = publishAttemptTransition
		restarted.runRunning.Store(true)
		f.e = restarted
		ageWalks(t, f, 40*time.Minute)
		for range 5 {
			f.now = reset.Add(-time.Second)
			f.e.planNow.Store(true)
			if f.check(t) {
				t.Fatal("walked before GitHub's retry time")
			}
		}
		if reads != 1 {
			t.Fatal("GitHub was asked again", reads)
		}
		f.reader.repository = nil
		f.now = reset
		f.e.planNow.Store(true)
		if !f.check(t) {
			t.Fatal("no walk after the limit ended")
		}
		if _, found := f.queued(t, 2); !found {
			t.Fatal("the front PR filed no request")
		}
	})
}

// Refused access is checked again every 30 minutes and no sooner. The lane is
// reported while that keeps failing, and not once access works again.
func TestRefusedAccessIsReportedAndRecovers(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2, 4)
		failing := func() []FailingLane {
			t.Helper()
			var lanes []FailingLane
			if err := f.store.BackgroundRead(t.Context(), func(ctx context.Context, tx *sql.Tx) (err error) {
				lanes, err = FailingLanes(ctx, tx, f.now)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return lanes
		}
		look := func() bool {
			t.Helper()
			f.e.planNow.Store(true)
			return f.check(t)
		}
		f.reader.repository = func(context.Context, int64) (reviewprovider.Repository, error) {
			return reviewprovider.Repository{}, &reviewprovider.Error{Code: "provider_unauthorized"}
		}
		if !look() || len(failing()) != 0 {
			t.Fatal("one refusal was reported, or no walk ran")
		}
		if got := schedulingLatest(t, f.attemptFixture); got.Reason != "source_unauthorized" {
			t.Fatal(got)
		}
		f.now = f.now.Add(29 * time.Minute)
		if look() {
			t.Fatal("checked again too soon")
		}
		f.now = f.now.Add(2 * time.Minute)
		if !look() {
			t.Fatal("refused access was not checked again")
		}
		if lanes := failing(); len(lanes) != 1 || lanes[0].Channel != channel || lanes[0].Reason != "source_unauthorized" {
			t.Fatal("the lasting refusal was not reported once", lanes)
		}
		f.reader.repository = nil
		ageWalks(t, f, 31*time.Minute)
		if !look() {
			t.Fatal("no walk after access was repaired")
		}
		if _, found := f.queued(t, 2); !found || len(failing()) != 0 {
			t.Fatal("the front PR filed no request, or the lane is still reported")
		}
	})
}
