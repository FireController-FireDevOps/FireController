package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// turnFixture runs automatic scheduling in Auto order, with the selection
// worker's readers available but its loop driven by the test.
type turnFixture struct {
	*attemptFixture
	reader  *refreshTestReader
	closed  map[int64]bool
	draft   map[int64]bool
	base    map[int64]string
	now     time.Time
	channel string
}

func newTurnFixture(t *testing.T, channel string, queue ...int64) *turnFixture {
	t.Helper()
	f := &turnFixture{attemptFixture: queueEnrollmentFixture(t), closed: map[int64]bool{}, draft: map[int64]bool{}, base: map[int64]string{}, now: time.Now(), channel: channel}
	f.reader = &refreshTestReader{pull: func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) { return f.pull(n), nil }}
	f.e.decisionHistory.inline = true
	f.e.schedulingNow = func() time.Time { return f.now }
	f.e.attemptNow = f.e.schedulingNow
	f.e.publishAttempt = publishAttemptTransition
	f.e.runRunning.Store(true)
	f.e.queueSortingWrites = true
	admissionSQL(t, f.attemptFixture, `INSERT INTO workers(project_id,id,name) VALUES(?,'selection-worker','Selector')`, attemptProject)
	f.configureQueue(t, 0, queue...)
	enable, _ := schedulingLaneHelpers(channel)
	enable(t, f.attemptFixture, 0, true)
	f.observe(t, queue...)
	return f
}

func (f *turnFixture) configureQueue(t *testing.T, previous int64, queue ...int64) {
	t.Helper()
	if _, err := f.e.Configure(t.Context(), f.scope(t, attemptProject, f.admin, true), fmt.Sprintf("turn-queue-%d", previous), Configuration{ExpectedRevision: &previous, CapabilityID: "test-capability", Mode: "independent", Queue: queue, QueueSortMode: "auto", Channels: []string{"cli", "hosted"}}); err != nil {
		t.Fatal(err)
	}
}

func (f *turnFixture) pull(n int64) reviewprovider.Pull {
	p := lifecyclePull(n)
	p.HeadSHA, p.BaseSHA, p.BaseRef, p.HeadRef = strings.Repeat("a", 40), strings.Repeat("b", 40), "main", fmt.Sprintf("branch-%d", n)
	p.HeadRepositoryID, p.ChangedFiles, p.IsDraft = 801, 1, new(f.draft[n])
	if base := f.base[n]; base != "" {
		p.BaseRef = base
	}
	if f.closed[n] {
		p.State = "closed"
	}
	return p
}

// observe records the current GitHub facts, as the observer does.
func (f *turnFixture) observe(t *testing.T, numbers ...int64) {
	t.Helper()
	repo := reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"}
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		pins, err := reviews.PinSourceMetadata(ctx, tx, attemptProject, numbers)
		if err != nil {
			return err
		}
		statuses := []reviews.SourceStatus{}
		for _, n := range numbers {
			statuses = append(statuses, reviews.SourceStatus{Pull: sourceDisplayPull(SourcePlan{Repository: repo, Pull: f.pull(n)})})
		}
		_, err = reviews.PublishSourceStatus(ctx, tx, core.Scope{ProjectID: attemptProject}, repo.ID, pins, statuses)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// promote marks one PR as the priority, which moves it to the front.
func (f *turnFixture) promote(t *testing.T, pull int64) {
	t.Helper()
	admissionSQL(t, f.attemptFixture, `INSERT INTO review_queue_priority VALUES(?1,1,?2) ON CONFLICT(project_id) DO UPDATE SET revision=revision+1,pulls_json=?2`, attemptProject, fmt.Sprintf("[%d]", pull))
	if got := nextReviewRead(t, f.attemptFixture).Queue; got[0] != pull {
		t.Fatal("mark did not reorder the queue", got)
	}
}

func (f *turnFixture) ask(t *testing.T, pull int64) Receipt {
	t.Helper()
	return f.enqueue(t, attemptProject, core.NewID("ask"), f.channel, pull, 1)
}

// claim tries to take the slot; an empty attempt means the request keeps waiting.
func (f *turnFixture) claim(t *testing.T, request Receipt) Attempt {
	t.Helper()
	a, err := f.e.StartAttempt(t.Context(), attemptProject, request.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// plan runs one ordinary planning pass if a waiting slot asked for it.
func (f *turnFixture) plan(t *testing.T) bool {
	t.Helper()
	f.e.automaticNext = time.Now().Add(time.Hour)
	planned, err := f.e.coordinateAutomaticHosted(t.Context(), map[string]TargetReader{"test-capability": f.reader})
	if err != nil {
		t.Fatal(err)
	}
	return planned
}

// check also runs the walk that pass planned, and reports whether there was one.
func (f *turnFixture) check(t *testing.T) bool {
	t.Helper()
	planned := f.plan(t)
	if planned {
		selectionNext(t, f.attemptFixture, f.reader)
	}
	return planned
}

// outwait claims until the limit lets the request through.
func (f *turnFixture) outwait(t *testing.T, request Receipt) Attempt {
	t.Helper()
	for range 10 {
		if a := f.claim(t, request); a.ID != "" {
			return a
		}
		f.now = f.now.Add(30 * time.Second)
	}
	t.Fatal("the limit had no effect")
	return Attempt{}
}

func (f *turnFixture) queued(t *testing.T, pull int64) (Receipt, bool) {
	t.Helper()
	var id string
	err := f.store.DB().QueryRow(`SELECT id FROM review_operations WHERE project_id=? AND channel=? AND pull_number=? AND state='queued'`, attemptProject, f.channel, pull).Scan(&id)
	if err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	return Receipt{ID: id}, id != ""
}

func (f *turnFixture) admit(t *testing.T, a Attempt, pull int64) (Attempt, error) {
	t.Helper()
	intent := ""
	if f.channel == "hosted" {
		intent = "marker"
	}
	anchor := attemptAnchor(attemptProject, pull)
	anchor.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, anchor, intent)
}

func (f *turnFixture) release(t *testing.T, a Attempt, err error) {
	t.Helper()
	attemptCode(t, err, ReviewOrderChangedReason)
	var state, reason, attempt string
	if err := f.store.DB().QueryRow(`SELECT state,reason,attempt_id FROM review_operations WHERE id=?`, a.OperationID).Scan(&state, &reason, &attempt); err != nil || state != "queued" || reason != ReviewOrderChangedReason || attempt != "" {
		t.Fatal("released request did not keep its place", state, reason, attempt, err)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`) != 0 {
		t.Fatal("released preparation kept its slot")
	}
	tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ValidateOperationWaitsSnapshot(t.Context(), tx); err != nil {
		t.Fatal("released request's history is not valid", err)
	}
}

func turnChannels(t *testing.T, run func(*testing.T, string)) {
	for _, channel := range []string{"hosted", "cli"} {
		t.Run(channel, func(t *testing.T) { run(t, channel) })
	}
}

// The front PR had no request when the slot opened: it is checked, files its
// own request and goes first. This is the case Ben reported on 22 Dec 2026.
func TestReviewTurnChecksUnrequestedPRAheadFirst(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2, 4)
		lower := f.ask(t, 4)
		if a := f.claim(t, lower); a.ID != "" {
			t.Fatal("a later PR took the slot before the front PR was checked")
		}
		priorityPending(t, f.attemptFixture)
		scope := f.scope(t, attemptProject, f.writer, false)
		if cause := f.e.queuedDiagnostic(t.Context(), scope, lower.ID, lower.Revision+1); cause != "queue_order_check" {
			t.Fatal("the waiting request does not say why", cause)
		}
		if !f.check(t) {
			t.Fatal("the waiting slot asked for no check")
		}
		front, found := f.queued(t, 2)
		if !found {
			t.Fatal("the ready front PR filed no request")
		}
		if a := f.claim(t, lower); a.ID != "" {
			t.Fatal("a later PR passed the front request")
		}
		if a := f.claim(t, front); a.ID == "" {
			t.Fatal("the front PR did not get the slot")
		}
	})
}

func TestReviewTurnStartsWhenPRsAheadAreNotReady(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2, 4)
		f.closed[2] = true
		lower := f.ask(t, 4)
		if a := f.claim(t, lower); a.ID != "" {
			t.Fatal("started unchecked")
		}
		f.check(t)
		a := f.claim(t, lower)
		if a.ID == "" {
			t.Fatal("a PR that is not ready kept the slot")
		}
		if _, err := f.admit(t, a, 4); err != nil {
			t.Fatal("an unchanged queue refused the start", err)
		}
	})
}

// A PR moved ahead while the request is prepared takes the slot, with or
// without a request of its own; the request behind it keeps its identity.
func TestReviewTurnOrderChangeDuringPreparation(t *testing.T) {
	for _, filed := range []bool{true, false} {
		t.Run(fmt.Sprintf("filed=%v", filed), func(t *testing.T) {
			f := newTurnFixture(t, "hosted", 2, 4)
			first := f.ask(t, 2)
			a := f.claim(t, first)
			if a.ID == "" {
				t.Fatal("front did not start")
			}
			if filed {
				f.ask(t, 4)
			}
			f.promote(t, 4)
			_, err := f.admit(t, a, 2)
			f.release(t, a, err)
			if !filed {
				if b := f.claim(t, first); b.ID != "" {
					t.Fatal("released request ignored the unchecked front")
				}
				f.check(t)
			}
			moved, found := f.queued(t, 4)
			if !found {
				t.Fatal("the moved PR has no request")
			}
			if b := f.claim(t, first); b.ID != "" {
				t.Fatal("released request passed the moved PR")
			}
			if b := f.claim(t, moved); b.ID == "" {
				t.Fatal("the moved PR did not get the slot")
			}
		})
	}
}

// Nothing already posted is ever withdrawn.
func TestReviewTurnLeavesStartedReviewAlone(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	a := f.claim(t, f.ask(t, 2))
	started, err := f.admit(t, a, 2)
	if err != nil {
		t.Fatal(err)
	}
	f.ask(t, 4)
	f.promote(t, 4)
	if _, err := f.e.Advance(t.Context(), attemptProject, started.ID, started.Revision, "active", "trigger_recorded", "comment_9"); err != nil {
		t.Fatal("an order change disturbed a started review", err)
	}
}

// Only a tail change happened: the front's preparation goes on.
func TestReviewTurnIgnoresTailChanges(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4, 6)
	f.closed[2] = true
	request := f.ask(t, 4)
	f.claim(t, request)
	f.check(t)
	a := f.claim(t, request)
	if a.ID == "" {
		t.Fatal("not started")
	}
	f.configureQueue(t, 1, 2, 4, 6, 8)
	if _, err := f.admit(t, a, 4); err != nil {
		t.Fatal("a tail change released the preparation", err)
	}
}

func TestReviewTurnFallsBackAtOnceWhenChecksAreImpossible(t *testing.T) {
	for name, block := range map[string]func(*testing.T, *turnFixture){
		"automatic off": func(t *testing.T, f *turnFixture) { schedulingEnable(t, f.attemptFixture, 1, false) },
		"no worker":     func(_ *testing.T, f *turnFixture) { f.e.runRunning.Store(false) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newTurnFixture(t, "hosted", 2, 4)
			lower := f.ask(t, 4)
			block(t, f)
			if a := f.claim(t, lower); a.ID == "" {
				t.Fatal("a filed request waited for a check that cannot happen")
			}
		})
	}
}

// A stuck check costs one slot two minutes in total, then the ready request
// goes ahead and the scheduling decisions say so. Preparation time is free.
func TestReviewTurnStuckCheckGivesUpVisibly(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4, 6)
	last := f.ask(t, 6)
	waited := time.Duration(0)
	var a Attempt
	for a = f.claim(t, last); a.ID == ""; a = f.claim(t, last) {
		if waited > reviewTurnCheckLimit {
			t.Fatal("still waiting after", waited)
		}
		// The order keeps changing; that must not restart the limit.
		if waited == time.Minute {
			f.promote(t, 4)
		}
		f.now, waited = f.now.Add(5*time.Second), waited+5*time.Second
	}
	if waited < reviewTurnCheckLimit {
		t.Fatal("gave up early", waited)
	}
	if _, err := f.admit(t, a, 6); err != nil {
		t.Fatal(err)
	}
	got, err := f.e.ReadSelectionDecisionHistory(t.Context(), f.scope(t, attemptProject, f.writer, false), "hosted", 0, 10)
	if err != nil || len(got.Items) == 0 {
		t.Fatal(got, err)
	}
	decision := got.Items[0]
	if decision.Outcome != "started_unchecked" || decision.Reason != "queue_check_timed_out" || len(decision.Candidates) != 3 || decision.Candidates[0].PullNumber != 4 || decision.Candidates[2].PullNumber != 6 {
		t.Fatalf("fallback is not visible: %+v", decision)
	}
	// The review keeps the reason itself, since the decision history is pruned.
	var kept string
	if err := f.store.DB().QueryRow(`SELECT started_ahead_json FROM review_execution_attempts WHERE id=?`, a.ID).Scan(&kept); err != nil || kept != "[4,2]" {
		t.Fatalf("the review does not say what it started before: %q %v", kept, err)
	}
}

// The limit never lets a request pass a known, ready one.
func TestReviewTurnLimitKeepsReadyRequestsInOrder(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4, 6)
	last := f.ask(t, 6)
	a := f.outwait(t, last)
	if a.ID == "" {
		t.Fatal("limit had no effect")
	}
	f.ask(t, 4)
	_, err := f.admit(t, a, 6)
	f.release(t, a, err)
}

// A long preparation is not lost discovery time: a mark near its end still counts.
func TestReviewTurnLongPreparationThenLateMove(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	a := f.claim(t, f.ask(t, 2))
	f.now = f.now.Add(4 * time.Minute)
	f.promote(t, 4)
	_, err := f.admit(t, a, 2)
	f.release(t, a, err)
}

// An outranked preparation asks CodeRabbit nothing. Repeated moves, filed or
// not, space the preparations out but never let a request pass one ahead of it.
func TestReviewTurnRepeatedMovesBackOff(t *testing.T) {
	for _, filed := range []bool{true, false} {
		t.Run(fmt.Sprintf("filed=%v", filed), func(t *testing.T) {
			f := newTurnFixture(t, "hosted", 2, 4, 6)
			request := f.ask(t, 2)
			if filed {
				f.ask(t, 4)
			}
			poster, bot := reviewprovider.Author{ID: 12, Login: "poster", Kind: "User"}, reviewprovider.Author{ID: 30, Login: "coderabbitai[bot]", Kind: "Bot"}
			for step := range 7 {
				f.promote(t, 2)
				waited := time.Duration(0)
				a := f.claim(t, request)
				for ; a.ID == ""; a = f.claim(t, request) {
					f.now, waited = f.now.Add(10*time.Second), waited+10*time.Second
					if waited > time.Hour {
						t.Fatal("the backoff has no end")
					}
				}
				if want := reviewTurnBackoff[min(max(step-1, 0), len(reviewTurnBackoff)-1)]; waited != want {
					t.Fatal("wrong spacing at", step, waited, want)
				}
				f.promote(t, 4)
				_, _, err := f.e.BeginHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, attemptAnchor(attemptProject, 2), poster, bot)
				f.release(t, a, err)
			}
			if n := attemptCount(t, f.store, `SELECT count(*) FROM review_hosted_allowance_queries`); n != 0 {
				t.Fatal("outranked preparations asked CodeRabbit", n)
			}
			f.promote(t, 2)
			f.now = f.now.Add(5 * time.Minute)
			if _, err := f.admit(t, f.claim(t, request), 2); err != nil {
				t.Fatal(err)
			}
			if lane := f.lane(); lane != (reviewLane{}) {
				t.Fatal("a started review kept the backoff", lane)
			}
		})
	}
}

func (f *turnFixture) lane() reviewLane {
	return f.e.reviewLanes.lanes[reviewLaneKey{attemptProject, f.channel}]
}

// The slot's wait survives a change of candidate: the new one gets the rest of
// the two minutes, not a fresh two.
func TestReviewTurnLimitKeptWhenCandidateChanges(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4, 6)
	first := f.ask(t, 6)
	f.claim(t, first)
	f.now = f.now.Add(50 * time.Second)
	f.claim(t, first)
	next := f.ask(t, 4)
	for range 2 {
		f.claim(t, first) // blocked by the earlier request now
		if a := f.claim(t, next); a.ID != "" {
			t.Fatal("gave up early")
		}
		f.now = f.now.Add(35 * time.Second)
	}
	if a := f.claim(t, next); a.ID == "" {
		t.Fatal("a new candidate restarted the limit", f.lane())
	}
}

// Another CLI account starting a review ahead of the wait is no new slot.
func TestReviewTurnUnrelatedStartKeepsLimit(t *testing.T) {
	f := newTurnFixture(t, "cli", 2, 4, 6)
	f.e.cliParallelLimit = 3
	waiting := f.ask(t, 6)
	f.claim(t, waiting)
	f.now = f.now.Add(time.Minute)
	f.claim(t, waiting)
	a := f.claim(t, f.ask(t, 2))
	if a.ID == "" {
		t.Fatal("the front PR did not start")
	}
	if _, err := f.admit(t, a, 2); err != nil {
		t.Fatal(err)
	}
	if lane := f.lane(); lane.waited != time.Minute {
		t.Fatal("an unrelated start changed the wait", lane)
	}
}

// A walk that a brief order change made worthless leaves the queue as it was.
// The waiting slot gets another walk, on the scheduler's retry spacing.
func TestReviewTurnWalksAgainAfterSwapBack(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4, 6)
	request := f.ask(t, 6)
	f.claim(t, request)
	if !f.plan(t) {
		t.Fatal("no check was planned")
	}
	f.reader.pull = func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		admissionSQL(t, f.attemptFixture, `INSERT INTO review_queue_priority VALUES(?,1,'[4]') ON CONFLICT(project_id) DO UPDATE SET pulls_json='[4]'`, attemptProject)
		return f.pull(n), nil
	}
	selectionNext(t, f.attemptFixture, f.reader)
	admissionSQL(t, f.attemptFixture, `DELETE FROM review_queue_priority`)
	f.reader.pull = func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) { return f.pull(n), nil }
	if _, found := f.queued(t, 2); found {
		t.Fatal("the overtaken walk filed a request")
	}
	f.e.planNow.Store(true)
	if f.check(t) {
		t.Fatal("walked again at once")
	}
	f.now = time.Now().Add(walkAgainDelay + time.Second) // the walk is stamped with the real time
	f.claim(t, request)
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("the unchecked PR was never walked again")
	}
	if _, found := f.queued(t, 2); !found {
		t.Fatal("the front PR filed no request")
	}
}

// The same without any request: automatic scheduling must not go idle because
// an overtaken walk already used the planning basis. Every further overtaken
// walk is retried too, each after twice the delay.
func TestReviewTurnOvertakenWalkIsRetriedWithoutRequest(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	live := f.reader.pull
	for walk := range 3 {
		f.e.planNow.Store(true)
		if !f.plan(t) {
			t.Fatal("no walk was planned")
		}
		f.reader.pull = func(ctx context.Context, repo string, n int64) (reviewprovider.Pull, error) {
			admissionSQL(t, f.attemptFixture, `INSERT INTO review_queue_priority VALUES(?,1,'[4]') ON CONFLICT(project_id) DO UPDATE SET pulls_json='[4]'`, attemptProject)
			return live(ctx, repo, n)
		}
		selectionNext(t, f.attemptFixture, f.reader)
		admissionSQL(t, f.attemptFixture, `DELETE FROM review_queue_priority`)
		f.reader.pull = live
		f.now = time.Now() // the walk is stamped with the real time
		f.e.planNow.Store(true)
		if f.plan(t) {
			t.Fatal("walked again at once")
		}
		f.now = f.now.Add(walkAgainDelay<<walk - time.Second)
		f.e.planNow.Store(true)
		if f.plan(t) {
			t.Fatal("walked again too soon")
		}
		f.now = f.now.Add(2 * time.Second)
	}
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("automatic scheduling went idle after an overtaken walk")
	}
	if _, found := f.queued(t, 2); !found {
		t.Fatal("the front PR filed no request")
	}
}

// The same after a GitHub timeout: the retry of that walk is overtaken, which
// must not leave the timeout's settled basis blocking the next walk.
func TestReviewTurnOvertakenRetryIsWalkedAgain(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	live := f.reader.pull
	f.e.planNow.Store(true)
	f.reader.repository = func(context.Context, int64) (reviewprovider.Repository, error) {
		return reviewprovider.Repository{}, context.DeadlineExceeded
	}
	if !f.check(t) {
		t.Fatal("no walk was planned")
	}
	f.reader.repository = nil
	ageSourceRetry(t, f.attemptFixture, schedulingLatest(t, f.attemptFixture).ID)
	f.e.planNow.Store(true)
	f.reader.pull = func(ctx context.Context, repo string, n int64) (reviewprovider.Pull, error) {
		admissionSQL(t, f.attemptFixture, `INSERT INTO review_queue_priority VALUES(?,1,'[4]') ON CONFLICT(project_id) DO UPDATE SET pulls_json='[4]'`, attemptProject)
		return live(ctx, repo, n)
	}
	if !f.check(t) {
		t.Fatal("the timeout was not retried")
	}
	if r := schedulingLatest(t, f.attemptFixture); r.Reason != "selection_changed" || r.Revision != 6 {
		t.Fatal("the retry was not overtaken", r)
	}
	admissionSQL(t, f.attemptFixture, `DELETE FROM review_queue_priority`)
	f.reader.pull = live
	f.now = time.Now().Add(6 * time.Minute)
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("automatic scheduling went idle after an overtaken retry")
	}
	if _, found := f.queued(t, 2); !found {
		t.Fatal("the front PR filed no request")
	}
}

// A local hold that lifts outside the planning digest is noticed even when no
// request waits.
func TestReviewTurnLiftedLocalHoldIsWalkedWithoutRequest(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2)
		limit := func(n int) {
			admissionSQL(t, f.attemptFixture, `UPDATE review_policy_config SET body_json=json_set(body_json,'$.max_review_files',?) WHERE project_id=?`, n, attemptProject)
		}
		f.reader.pull = func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
			p := f.pull(n)
			p.ChangedFiles = 500
			return p, nil
		}
		limit(100)
		f.e.planNow.Store(true)
		if !f.check(t) {
			t.Fatal("no walk was planned")
		}
		f.now = time.Now().Add(6 * time.Minute)
		f.e.planNow.Store(true)
		if f.plan(t) {
			t.Fatal("a held PR was walked again for nothing")
		}
		limit(1000)
		f.e.planNow.Store(true)
		if !f.check(t) {
			t.Fatal("the lifted hold was never noticed")
		}
		if _, found := f.queued(t, 2); !found {
			t.Fatal("the PR filed no request")
		}
	})
}

// A cached read older than what is stored must neither decide the walk nor
// replace the stored state.
func TestReviewTurnOldCachedReadDoesNotDecide(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2, 4)
		old := f.pull(2)
		old.IsDraft = new(true)
		f.e.syncedPulls.store(f.e.syncedPulls.generation(801, 2), old, time.Now())
		f.e.planNow.Store(true)
		if !f.check(t) {
			t.Fatal("no walk was planned")
		}
		if _, passed := f.queued(t, 4); passed {
			t.Fatal("an old cached Draft let a later PR pass")
		}
		if _, found := f.queued(t, 2); !found {
			t.Fatal("the ready front PR filed no request")
		}
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			facts, err := readTurnFacts(ctx, tx, attemptProject, []int64{2})
			if err == nil && *facts[2].Draft {
				t.Error("an old cached read replaced the stored state")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// PR 2 was held for a local reason that is no part of the planning digest. Once
// that clears, the stored walk must not keep it out, and planning asks for it.
func TestReviewTurnRechecksLocalState(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	policy := `UPDATE review_policy_config SET body_json=json_set(body_json,'$.max_review_files',?) WHERE project_id=?`
	files := int64(500)
	f.reader.pull = func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		p := f.pull(n)
		if n == 2 {
			p.ChangedFiles = files
		}
		return p, nil
	}
	admissionSQL(t, f.attemptFixture, policy, 100, attemptProject)
	request := f.ask(t, 4)
	f.claim(t, request)
	f.check(t)
	f.e.planNow.Store(true)
	f.check(t)
	if o, eligible, err := f.e.pendingCandidate(t.Context(), pendingCandidateID{attemptProject, request.ID}); err != nil || !eligible {
		t.Fatal("a PR over the file limit kept the slot", o.Reason, err)
	}
	admissionSQL(t, f.attemptFixture, policy, 1000, attemptProject)
	if a := f.claim(t, request); a.ID != "" {
		t.Fatal("a lifted local hold was ignored")
	}
	f.now = time.Now().Add(walkAgainDelay + time.Second) // the walk is stamped with the real time
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("the PR was not walked again")
	}
	if front, found := f.queued(t, 2); !found || f.claim(t, front).ID == "" {
		t.Fatal("the PR did not go first")
	}
}

// A preparation released after its allowance answer keeps that history, and
// the next preparation asks again rather than reusing the old answer.
func TestReviewTurnReleaseAfterAllowanceQuestion(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	request := f.ask(t, 2)
	a := f.claim(t, request)
	q, _, err := f.e.BeginHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, attemptAnchor(attemptProject, 2), reviewprovider.Author{ID: 12, Login: "poster", Kind: "User"}, reviewprovider.Author{ID: 30, Login: "coderabbitai[bot]", Kind: "Bot"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.ConfirmHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, hostedQueryComment(t, q)); err != nil {
		t.Fatal(err)
	}
	f.ask(t, 4)
	f.promote(t, 4)
	_, err = f.admit(t, a, 2)
	f.release(t, a, err)
	f.promote(t, 2)
	b := f.claim(t, request)
	if b.ID == "" || b.ID == a.ID {
		t.Fatal("the request did not get a fresh preparation", b)
	}
	if _, err := f.e.ReadHostedAllowanceQuery(t.Context(), attemptProject, b.ID); err == nil {
		t.Fatal("the old allowance answer was reused")
	}
}

// A CLI request can be released after its login's remaining reviews were saved.
// That answer stays valid history: on 24 Dec 2026 it stopped every CLI review.
func TestReviewTurnReleaseAfterCLIAllowance(t *testing.T) {
	f := newTurnFixture(t, "cli", 2, 4)
	request := f.ask(t, 2)
	a := f.claim(t, request)
	f.ask(t, 4)
	f.promote(t, 4)
	f.release(t, a, admitWithAllowance(t, f.attemptFixture, a, attemptProject, 2, 2))
	if err := ValidateAllowanceSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal("the saved answer is not valid history", err)
	}
	remaining, at, err := f.e.latestCLICapacityAllowance(t.Context(), f.store.DB(), a.Provider, a.Account)
	if err != nil || remaining != 2 || at.IsZero() {
		t.Fatal("the login lost its newest answer", remaining, at, err)
	}
	moved, _ := f.queued(t, 4)
	if b := f.claim(t, moved); b.ID == "" {
		t.Fatal("the moved PR did not get the slot")
	}
}

// A request that waited out a CodeRabbit cooldown and was then released keeps
// both parts of its history valid.
func TestReviewTurnReleaseAfterCooldown(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	request := f.ask(t, 2)
	due := priorityCooldown(t, f.attemptFixture, request, 2, time.Minute)
	f.now = due.Add(time.Second)
	a := f.claim(t, request)
	if a.ID == "" {
		t.Fatal("the cooldown did not end")
	}
	f.ask(t, 4)
	f.promote(t, 4)
	_, err := f.admit(t, a, 2)
	f.release(t, a, err)
}

// The check is stored: a restart neither repeats it nor forgets it.
func TestReviewTurnCheckSurvivesRestart(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	f.draftFront(t)
	request := f.ask(t, 4)
	f.claim(t, request)
	f.check(t)
	e, err := New(f.store, attemptCapabilities)
	if err != nil {
		t.Fatal(err)
	}
	e.schedulingNow, e.attemptNow, e.publishAttempt = f.e.schedulingNow, f.e.attemptNow, publishAttemptTransition
	e.runRunning.Store(true)
	f.e = e
	if a := f.claim(t, request); a.ID == "" {
		t.Fatal("a restart lost the check")
	}
}

// draftFront makes PR 2 a marked Draft that only GitHub knows about yet.
func (f *turnFixture) draftFront(t *testing.T) {
	t.Helper()
	f.draft[2] = true
	f.promote(t, 2)
}

// A PR that is stored as Draft needs no walk at all.
func TestReviewTurnPassesKnownDraftAtOnce(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	f.draftFront(t)
	f.observe(t, 2)
	if a := f.claim(t, f.ask(t, 4)); a.ID == "" {
		t.Fatal("waited for a known Draft")
	}
}

// The walk read PR 2 as Draft; it left Draft, and that was stored, before the
// walk was recorded. The old verdict must not cover the new state.
func TestReviewTurnRejectsStaleDraftVerdict(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	f.draftFront(t)
	f.observe(t, 2)
	request := f.ask(t, 4)
	f.e.planNow.Store(true)
	if !f.plan(t) {
		t.Fatal("no check was planned")
	}
	reading := false
	f.reader.pull = func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		p := f.pull(n)
		if n == 2 && !reading {
			reading = true
			f.draft[2] = false
			f.observe(t, 2)
		}
		return p, nil
	}
	selectionNext(t, f.attemptFixture, f.reader)
	if !reading {
		t.Fatal("the walk never read PR 2")
	}
	if a := f.claim(t, request); a.ID != "" {
		t.Fatal("a stale Draft verdict let a later PR pass a ready one")
	}
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("the changed PR was not checked again")
	}
	if front, found := f.queued(t, 2); !found || f.claim(t, front).ID == "" {
		t.Fatal("the PR that left Draft did not go first")
	}
}

// A verdict is stored with the walk: if the walk's write is undone, so is it.
func TestReviewTurnForgetsAbandonedWalk(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	f.draftFront(t)
	request := f.ask(t, 4)
	f.claim(t, request)
	f.plan(t)
	admissionSQL(t, f.attemptFixture, `UPDATE projects SET github_repository_id=899 WHERE id=?`, attemptProject)
	selectionNext(t, f.attemptFixture, f.reader)
	admissionSQL(t, f.attemptFixture, `UPDATE projects SET github_repository_id=801 WHERE id=?`, attemptProject)
	if a := f.claim(t, request); a.ID != "" {
		t.Fatal("a walk of another repository counted")
	}
}

// The limit is elapsed time: how often the supervisor looks does not matter.
func TestReviewTurnLimitWithSparsePolls(t *testing.T) {
	for _, gap := range []time.Duration{time.Second, 11 * time.Second, 50 * time.Second} {
		f := newTurnFixture(t, "hosted", 2, 4)
		request, waited := f.ask(t, 4), time.Duration(0)
		for f.claim(t, request).ID == "" {
			if waited > reviewTurnCheckLimit {
				t.Fatal("never gave up", gap)
			}
			f.now, waited = f.now.Add(gap), waited+gap
		}
		if waited < reviewTurnCheckLimit {
			t.Fatal("gave up early", gap, waited)
		}
	}
}

// Time the slot was not free for another reason is not lost checking time.
func TestReviewTurnWaitExcludesOtherBlocks(t *testing.T) {
	f := newTurnFixture(t, "cli", 2, 4)
	request := f.ask(t, 4)
	f.claim(t, request)
	admissionSQL(t, f.attemptFixture, `INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id) SELECT 'other_attempt',id,project_id,'coderabbit','account','failed',1,'null','','' FROM review_operations WHERE id=?`, request.ID)
	f.e.cliParallelLimit = 1
	admissionSQL(t, f.attemptFixture, `INSERT INTO review_execution_reservations(provider,repository_id,pull_number,action_class,account,attempt_id) VALUES('coderabbit',999,1,'cli','test-account','other_attempt')`)
	f.now = f.now.Add(time.Minute)
	if o, eligible, err := f.e.pendingCandidate(t.Context(), pendingCandidateID{attemptProject, request.ID}); err != nil || !eligible {
		t.Fatal("the blocked wait was not ended", o.Reason, err)
	}
	f.claim(t, request)
	if o, _, err := f.e.pendingCandidate(t.Context(), pendingCandidateID{attemptProject, request.ID}); err != nil || o.Reason != "" {
		t.Fatal("the blocked wait still runs", o.Reason, err)
	}
	f.now = f.now.Add(time.Hour)
	admissionSQL(t, f.attemptFixture, `DELETE FROM review_execution_reservations WHERE attempt_id='other_attempt'`)
	admissionSQL(t, f.attemptFixture, `DELETE FROM review_execution_attempts WHERE id='other_attempt'`)
	if a := f.claim(t, request); a.ID != "" {
		t.Fatal("the blocked hour counted toward the limit")
	}
}

// The same race with no request filed yet: the walk must not file one for PR 4
// from what it read, and its record must stay valid.
func TestReviewTurnOvertakenWalkFilesNothing(t *testing.T) {
	turnChannels(t, func(t *testing.T, channel string) {
		f := newTurnFixture(t, channel, 2, 4)
		f.draftFront(t)
		f.observe(t, 2)
		f.e.planNow.Store(true)
		if !f.plan(t) {
			t.Fatal("no walk was planned")
		}
		f.reader.pull = func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
			p := f.pull(n)
			if n == 4 && f.draft[2] {
				f.draft[2] = false
				f.observe(t, 2)
			}
			return p, nil
		}
		selectionNext(t, f.attemptFixture, f.reader)
		if _, found := f.queued(t, 4); found || f.draft[2] {
			t.Fatal("a request was filed from an overtaken walk")
		}
		tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		err = ValidateSchedulingSnapshot(t.Context(), tx)
		tx.Rollback()
		if err != nil {
			t.Fatal("the overtaken walk left an invalid record", err)
		}
		f.e.planNow.Store(true)
		f.check(t)
		if _, found := f.queued(t, 2); !found {
			t.Fatal("the changed PR was not picked by the next walk")
		}
	})
}

// Stored state that merely lags behind GitHub is no change during the walk: it
// must not keep automatic reviews from being filed.
func TestReviewTurnLaggingStoredStateStillFiles(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	f.e.publishAttempt = nil // walks then publish nothing they read
	f.reader.pull = func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		p := f.pull(n)
		p.HeadSHA = strings.Repeat("d", 40)
		return p, nil
	}
	f.e.planNow.Store(true)
	if !f.check(t) {
		t.Fatal("no walk was planned")
	}
	if _, found := f.queued(t, 2); !found {
		t.Fatal("lagging stored state stopped the queue")
	}
}

// A refusal made in independent mode says nothing about stacked mode.
func TestReviewTurnRefusalEndsWithConfiguration(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	configure := func(previous int64, mode string) {
		t.Helper()
		if _, err := f.e.Configure(t.Context(), f.scope(t, attemptProject, f.admin, true), "turn-mode-"+mode, Configuration{ExpectedRevision: &previous, CapabilityID: "test-capability", Mode: mode, Queue: []int64{2, 4}, QueueSortMode: "manual", Channels: []string{"cli", "hosted"}}); err != nil {
			t.Fatal(err)
		}
	}
	configure(1, "independent")
	f.base[2] = "branch-8"
	f.observe(t, 2)
	request := f.enqueue(t, attemptProject, core.NewID("ask"), f.channel, 4, 2)
	f.claim(t, request)
	f.check(t)
	if o, eligible, err := f.e.pendingCandidate(t.Context(), pendingCandidateID{attemptProject, request.ID}); err != nil || !eligible {
		t.Fatal("a refused PR kept the slot", o.Reason, err)
	}
	configure(2, "stacked")
	// The old request is held for the change; someone asks again.
	f.claim(t, request)
	request = f.enqueue(t, attemptProject, core.NewID("ask"), f.channel, 4, 3)
	if a := f.claim(t, request); a.ID != "" {
		t.Fatal("a refusal from another mode let a later PR pass")
	}
}

// A block that keeps the request out of the supervisor's list stops the clock
// and keeps the time already waited.
func TestReviewTurnHiddenBlockStopsClock(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	request := f.ask(t, 4)
	poll := func() {
		t.Helper()
		if _, err := f.e.pendingSchedulingCandidates(t.Context(), false); err != nil {
			t.Fatal(err)
		}
	}
	f.claim(t, request)
	for range 2 {
		f.now = f.now.Add(30 * time.Second)
		poll()
		f.claim(t, request)
	}
	admissionSQL(t, f.attemptFixture, `INSERT INTO review_pull_scheduling(project_id,pull_number,revision,paused,reason,actor_id,updated_at) VALUES(?,4,1,1,'','actor',?)`, attemptProject, stamp())
	for range 60 {
		f.now = f.now.Add(time.Minute)
		poll()
	}
	admissionSQL(t, f.attemptFixture, `DELETE FROM review_pull_scheduling`)
	poll()
	if a := f.claim(t, request); a.ID != "" || f.lane().waited != time.Minute {
		t.Fatal("a blocked hour counted toward the limit", f.lane())
	}
}

// With the request list full, no walk can run, so waiting for one is pointless.
func TestReviewTurnFullRequestListDoesNotWait(t *testing.T) {
	queue := []int64{2}
	for n := int64(1); n <= requestProjectCapacity; n++ {
		queue = append(queue, 2+2*n)
	}
	f := newTurnFixture(t, "hosted", queue...)
	first := f.ask(t, 4)
	for _, n := range queue[2 : len(queue)-1] {
		f.ask(t, n)
	}
	if a := f.claim(t, first); a.ID != "" {
		t.Fatal("did not wait while a walk was possible")
	}
	f.ask(t, queue[len(queue)-1])
	if a := f.claim(t, first); a.ID == "" {
		t.Fatal("waited for a walk that cannot run")
	}
}

// Rate limits and other provider failures are not answered with new walks,
// however long the slot waits.
func TestReviewTurnProviderFailureIsNoReasonToWalkAgain(t *testing.T) {
	for _, code := range []string{"provider_rate_limited", "provider_unauthorized", "provider_invalid_response"} {
		t.Run(code, func(t *testing.T) {
			f := newTurnFixture(t, "hosted", 2, 4)
			f.reader.pull = func(context.Context, string, int64) (reviewprovider.Pull, error) {
				return reviewprovider.Pull{}, &reviewprovider.Error{Code: code}
			}
			request := f.ask(t, 4)
			f.claim(t, request)
			f.check(t)
			walks := attemptCount(t, f.store, `SELECT count(*) FROM review_selections`)
			for range 8 {
				f.now = f.now.Add(20 * time.Second)
				f.e.planNow.Store(true)
				if f.check(t) {
					t.Fatal("walked again")
				}
			}
			if n := attemptCount(t, f.store, `SELECT count(*) FROM review_selections`); n != walks {
				t.Fatal("extra walks", walks, n)
			}
		})
	}
}

// A failing GitHub read is retried on the scheduler's own schedule, however
// often the waiting slot asks.
func TestReviewTurnHonoursSourceRetryDelay(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	f.reader.pull = func(context.Context, string, int64) (reviewprovider.Pull, error) {
		return reviewprovider.Pull{}, context.DeadlineExceeded
	}
	request := f.ask(t, 4)
	f.claim(t, request)
	f.check(t)
	walks := attemptCount(t, f.store, `SELECT count(*) FROM review_selections`)
	for range 5 {
		f.now = f.now.Add(5 * time.Second)
		f.claim(t, request)
		f.e.planNow.Store(true)
		if f.check(t) {
			t.Fatal("a failed walk was repeated before its retry was due")
		}
	}
	if n := attemptCount(t, f.store, `SELECT count(*) FROM review_selections`); n != walks {
		t.Fatal("extra walks", walks, n)
	}
}

// PR 8 joins the queue and is marked while PR 2 is prepared. The allowance
// question already sees the new queue.
func TestReviewTurnAllowanceUsesLatestQueue(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4)
	a := f.claim(t, f.ask(t, 2))
	f.configureQueue(t, 1, 2, 4, 8)
	f.observe(t, 8)
	f.promote(t, 8)
	_, _, err := f.e.BeginHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, attemptAnchor(attemptProject, 2), reviewprovider.Author{ID: 12, Login: "poster", Kind: "User"}, reviewprovider.Author{ID: 30, Login: "coderabbitai[bot]", Kind: "Bot"})
	f.release(t, a, err)
}

// PRs marked ahead after the limit passed are named too.
func TestReviewTurnLateMoveIsNamed(t *testing.T) {
	f := newTurnFixture(t, "hosted", 2, 4, 6)
	request := f.ask(t, 4)
	a := f.outwait(t, request)
	f.promote(t, 6)
	if _, err := f.admit(t, a, 4); err != nil {
		t.Fatal(err)
	}
	got, err := f.e.ReadSelectionDecisionHistory(t.Context(), f.scope(t, attemptProject, f.writer, false), "hosted", 0, 10)
	if err != nil || len(got.Items) == 0 || len(got.Items[0].Candidates) != 3 || got.Items[0].Candidates[0].PullNumber != 6 || got.Items[0].Candidates[1].PullNumber != 2 {
		t.Fatalf("the late move is not named: %+v %v", got, err)
	}
}

// What GitHub refused counts only while the walk's source, parents included, is
// still what is stored.
func TestReviewTurnSourceRefusalNeedsCurrentWalk(t *testing.T) {
	parent, child := strings.Repeat("a", 40), strings.Repeat("c", 40)
	base := strings.Repeat("b", 40)
	facts := func(parentDraft, childDraft bool) map[int64]turnFacts {
		return map[int64]turnFacts{
			2: {State: "open", HeadSHA: parent, BaseRef: "main", BaseSHA: base, Draft: &parentDraft},
			4: {State: "open", HeadSHA: child, BaseRef: "branch-2", BaseSHA: parent, Draft: &childDraft},
		}
	}
	frame := func(childReason string) sourceFrame {
		return sourceFrame{repository: 801, prefix: []framePull{
			{Number: 2, State: "open", HeadSHA: parent, BaseRef: "main", BaseSHA: base, ParentSHA: base},
			{Number: 4, State: "open", HeadSHA: child, BaseRef: "branch-2", BaseSHA: parent, ParentSHA: parent, ParentPullNumber: 2, SourceReason: childReason},
		}}
	}
	judge := func(f sourceFrame, stored map[int64]turnFacts) evaluatedReview {
		t.Helper()
		plans := turnPlans(f, stored)
		result, err := evaluateCandidateLocalState(plans[4], plans, func(p *SourcePlan) (evaluatedReview, error) {
			if p.SourceReason != "" {
				return evaluatedReview{state: "held", reason: p.SourceReason, plan: p}, nil
			}
			return evaluatedReview{state: "ready", plan: p}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := judge(frame(""), facts(true, false)); got.blockingReason != "pull_draft" {
		t.Fatal("a Draft parent did not hold its child", got)
	}
	if got := judge(frame(""), facts(false, false)); got.state != "ready" {
		t.Fatal("a parent that left Draft still held its child", got)
	}
	moved := facts(false, false)
	moved[2] = turnFacts{State: "open", HeadSHA: base, BaseRef: "main", BaseSHA: base}
	if got := judge(frame(""), moved); got.blockingReason != "parent_source_unavailable" {
		t.Fatal("a moved parent was still used", got)
	}
	if got := judge(frame("parent_unavailable"), facts(false, false)); got.reason != "parent_unavailable" {
		t.Fatal("a current refusal was ignored", got)
	}
	if got := judge(frame("parent_unavailable"), moved); got.blockingReason != "parent_source_unavailable" {
		t.Fatal("a refusal outlived the source it was made for", got)
	}
	if got := judge(frame("pull_draft"), facts(false, false)); got.state != "ready" {
		t.Fatal("a stale Draft refusal held", got)
	}
}
