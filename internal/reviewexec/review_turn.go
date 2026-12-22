package reviewexec

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/adoptionholds"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const (
	// reviewTurnCheckLimit is the longest one free slot waits for PRs ahead
	// that nobody has checked. Afterwards the first request goes ahead and
	// says so. This is the only place the limit is set.
	reviewTurnCheckLimit = 2 * time.Minute
	// reviewTurnSampleLimit bounds the time one look can add to that wait, so a
	// block nobody observed counts for no more than this.
	reviewTurnSampleLimit = time.Minute
	// walkAgainDelay is the first pause between walks of the same facts, and
	// walkAgainDelayLimit the longest.
	walkAgainDelay      = 30 * time.Second
	walkAgainDelayLimit = 5 * time.Minute
	// walkFailedDelay is the pause before a new walk after a passing failure whose
	// own retries are used up or cannot run.
	walkFailedDelay = 30 * time.Minute
)

// reviewTurnBackoff spaces repeated releases in one lane before a review
// starts. The last step repeats. Releasing never shortens a wait.
var reviewTurnBackoff = [...]time.Duration{0, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

type reviewLaneKey struct{ project, channel string }

// reviewLane is one project and channel's wait for its next free slot. It
// belongs to the slot, not to a request, so a change of candidate keeps it. It
// lives in memory: a restart starts the wait again.
type reviewLane struct {
	waited    time.Duration
	seen      time.Time // last look while the slot waited; zero while it does not
	behind    int64     // the first unchecked PR it last waited for
	releases  int
	notBefore time.Time
}

type reviewLanes struct {
	mu    sync.Mutex
	lanes map[reviewLaneKey]reviewLane
}

func (l *reviewLanes) update(o Operation, change func(*reviewLane)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := reviewLaneKey{o.ProjectID, o.Channel}
	lane := l.lanes[key]
	change(&lane)
	if lane == (reviewLane{}) {
		delete(l.lanes, key)
		return
	}
	if l.lanes == nil {
		l.lanes = map[reviewLaneKey]reviewLane{}
	}
	l.lanes[key] = lane
}

// turnFacts is one PR's stored GitHub state, as far as readiness depends on it.
type turnFacts struct {
	State, HeadSHA, BaseRef, BaseSHA string
	Draft                            *bool
}

// matches reports whether a GitHub read shows this stored state. Older stored
// state may not say whether the PR is a Draft.
func (f turnFacts) matches(pull reviewprovider.Pull) bool {
	state := pull.State
	if pull.Merged {
		state = "merged"
	}
	return f.State == state && f.HeadSHA == pull.HeadSHA && f.BaseRef == pull.BaseRef && f.BaseSHA == pull.BaseSHA &&
		(f.Draft == nil || pull.IsDraft != nil && *f.Draft == *pull.IsDraft)
}

// readTurnFacts omits a PR whose state nobody has stored yet.
func readTurnFacts(ctx context.Context, tx *sql.Tx, project string, numbers []int64) (map[int64]turnFacts, error) {
	facts := map[int64]turnFacts{}
	present, err := automaticWorkspacePresent(ctx, tx)
	if err != nil || !present || len(numbers) == 0 {
		return facts, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT c.number,p.state,p.head_sha,p.base_ref,p.base_sha,json_extract(p.metadata_json,'$.is_draft')
 FROM json_each(?) q CROSS JOIN review_current_pulls c ON c.project_id=? AND c.number=q.value
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions p ON p.project_id=m.project_id AND p.number=m.number AND p.version_revision=m.version_revision
 WHERE p.head_sha<>''`, encoded(numbers), project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int64
		var f turnFacts
		if err := rows.Scan(&number, &f.State, &f.HeadSHA, &f.BaseRef, &f.BaseSHA, &f.Draft); err != nil {
			return nil, err
		}
		facts[number] = f
	}
	return facts, rows.Err()
}

// walkContradicted reports whether a PR's stored state changed while the walk
// ran and is not what the walk read, for example because the PR left Draft.
// State that merely was not stored, such as a PR nobody published yet, does not
// contradict the walk; otherwise that PR would stop automatic reviews for good.
func walkContradicted(ctx context.Context, tx *sql.Tx, project string, choice runChoice) (bool, error) {
	numbers := make([]int64, 0, len(choice.prefix))
	for _, plan := range choice.prefix {
		numbers = append(numbers, plan.Pull.Number)
	}
	facts, err := readTurnFacts(ctx, tx, project, numbers)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(choice.prefix, func(plan SourcePlan) bool {
		stored, found := facts[plan.Pull.Number]
		if !found || plan.retainedMerged || plan.schedulingPaused || encoded(stored) == encoded(choice.startFacts[plan.Pull.Number]) {
			return false
		}
		return !stored.matches(plan.Pull)
	}), nil
}

type walkEnd int

const (
	walkInterrupted walkEnd = iota // it reached no verdict on these facts
	walkJudged
	walkFailed
)

// walkEnding says what a finished automatic walk means for walking the same
// facts again. Only known verdicts and failures are listed: any other end counts
// as interrupted, so that a new reason cannot stop automatic reviews for good.
func walkEnding(state, reason string) walkEnd {
	if state != "held" || perPullSourceHold(reason) {
		return walkJudged
	}
	switch reason {
	case "source_obligations_pending", "routed_findings_pending", "external_hosted_pending", hostedCaptureAttentionHold,
		"review_evidence_pending", "pull_scheduling_paused", "project_file_limit", "automatic_intent_retained", "pull_not_open", "predecessor_unfinished":
		return walkJudged
	case "source_rate_limited", "source_unauthorized", "source_not_found", "source_response_invalid", "source_unavailable", "observation_incomplete":
		return walkFailed
	}
	if globalSourceHold(reason) || slices.Contains(automaticSourceHoldReasons[:], reason) {
		return walkFailed
	}
	return walkInterrupted
}

// passingSourceFailure reports a failed walk whose cause can go away without
// changing any fact that planning compares. Refused access, an invalid response
// and damaged findings or evidence need somebody to act.
func passingSourceFailure(reason string) bool {
	return slices.Contains(automaticSourceHoldReasons[:], reason) || reason == "source_unavailable" || reason == "observation_incomplete"
}

// turnPlans pairs the last walk's source with the stored facts. It keeps only
// PRs that still are what the walk read, and drops a source refusal that may no
// longer hold: the refused PR then counts as unchecked.
func turnPlans(f sourceFrame, facts map[int64]turnFacts) map[int64]*SourcePlan {
	plans := f.plans()
	current := func(p SourcePlan) bool {
		stored, found := facts[p.Pull.Number]
		p.Pull.IsDraft = stored.Draft // the frame does not keep it
		return !found || stored.matches(p.Pull)
	}
	unchanged := true
	byNumber := map[int64]*SourcePlan{}
	for i := range plans {
		if p := &plans[i]; current(*p) {
			p.Pull.IsDraft = facts[p.Pull.Number].Draft
			byNumber[p.Pull.Number] = p
		} else if !p.schedulingPaused {
			unchanged = false
		}
	}
	for _, p := range byNumber {
		// A refusal does not name the parent it was made for, so any source
		// change in the walk undoes it.
		if p.SourceReason != "" && (!unchanged || p.SourceReason == "pull_draft" && p.Pull.IsDraft != nil && !*p.Pull.IsDraft) {
			p.SourceReason = ""
		}
	}
	return byNumber
}

// unsettledAhead lists the PRs ahead of o in the current queue that may be ready
// but have no live request. Their local state is evaluated now, exactly as the
// planner does; only what GitHub refused is taken from the last walk, while it
// still matches the stored facts. With first, it stops at one. Without a PR
// number in o it covers the whole queue.
func (e *Engine) unsettledAhead(ctx context.Context, tx *sql.Tx, o Operation, first bool) ([]int64, error) {
	unsettled, err := e.readUnsettledAhead(e.withSchedulingNow(ctx), tx, o, first)
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code != "overloaded" {
		// Damaged facts about another PR stop its discovery, not this review.
		slog.WarnContext(ctx, "Queue check unavailable", "project_id", o.ProjectID, "channel", o.Channel, "code", failure.Code)
		return nil, nil
	}
	return unsettled, err
}

func (e *Engine) readUnsettledAhead(ctx context.Context, tx *sql.Tx, o Operation, first bool) ([]int64, error) {
	if !e.runRunning.Load() {
		return nil, nil // nothing would check them
	}
	var total, local int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(project_id=?),0) FROM review_operations WHERE state IN ('queued','preparing','posting','active','uncertain')`, o.ProjectID).Scan(&total, &local); err != nil {
		return nil, err
	}
	if total >= requestGlobalCapacity || local >= requestProjectCapacity {
		return nil, nil // no walk runs, and no further request fits
	}
	c, configured, err := readConfiguration(ctx, tx, o.ProjectID)
	if err != nil {
		return nil, err
	}
	order, err := orderedConfiguredQueue(ctx, tx, o.ProjectID, c)
	if err != nil {
		return nil, err
	}
	position := slices.Index(order, o.PullNumber)
	if o.PullNumber == 0 {
		position = len(order) // planning asks about the whole queue
	}
	if position < 1 {
		return nil, nil
	}
	s, err := readScheduling(ctx, tx, o.ProjectID)
	if err != nil || !automaticChannelEnabled(s, o.Channel) {
		return nil, err
	}
	if _, err := e.store.ProjectAutomationScope(ctx, tx, o.ProjectID, s.actor, s.AuthorizingWorkerID, s.credential); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.value FROM json_each(?1) q
 WHERE NOT EXISTS(SELECT 1 FROM review_operations o WHERE o.project_id=?2 AND o.pull_number=q.value AND o.channel=?3 AND o.state IN ('queued','preparing','posting','active','uncertain'))
 AND NOT EXISTS(SELECT 1 FROM review_pull_scheduling p WHERE p.project_id=?2 AND p.pull_number=q.value AND p.paused=1)
 ORDER BY q.key`, encoded(order[:position]), o.ProjectID, o.Channel)
	if err != nil {
		return nil, err
	}
	var ahead []int64
	for rows.Next() {
		var number int64
		if err := rows.Scan(&number); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		ahead = append(ahead, number)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(ahead) == 0 {
		return nil, err
	}
	f, _, err := readSourceFrame(ctx, tx, o.ProjectID, o.Channel)
	if err != nil {
		return nil, err
	}
	// One indexed frame serves every dependency read of this decision.
	frame := indexAutomaticFrame(f)
	ctx = context.WithValue(ctx, automaticFrameKey{}, automaticFrameSnapshot{o.ProjectID, o.Channel, frame, len(frame) > 0, nil})
	needed := slices.Clone(ahead)
	for number := range frame {
		needed = append(needed, number)
	}
	facts, err := readTurnFacts(ctx, tx, o.ProjectID, needed)
	if err != nil {
		return nil, err
	}
	revision, err := automaticChannelBasisRevision(ctx, tx, o.ProjectID, o.Channel)
	if err != nil {
		return nil, err
	}
	policy, err := readPolicy(ctx, tx, o.ProjectID)
	if err != nil {
		return nil, err
	}
	var repo int64
	if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, o.ProjectID).Scan(&repo); err != nil {
		return nil, err
	}
	plans := map[int64]*SourcePlan{}
	if f.repository == repo && f.configuration == configured {
		// Another configuration, such as stacked instead of independent mode,
		// can lift a refusal without any source change.
		plans = turnPlans(f, facts)
	}
	merged, err := readRunHistory(ctx, tx, o.ProjectID, repo, ahead)
	if err != nil {
		return nil, err
	}
	open := adoptionholds.OpenInSnapshot(tx, o.ProjectID)
	evaluate := func(plan *SourcePlan) (evaluatedReview, error) {
		return e.evaluatePlanWithObligations(ctx, tx, Run{ProjectID: o.ProjectID, Channel: o.Channel}, repo, plan, policy.Policy, func(ctx context.Context, number int64) error {
			pending, err := open(ctx, number)
			return requireNoSourceObligations(pending, err)
		})
	}
	var unsettled []int64
	for _, number := range ahead {
		stored, found := facts[number]
		if _, done := merged[number]; done || stored.State == "closed" || stored.State == "merged" || stored.Draft != nil && *stored.Draft {
			continue
		}
		plan := plans[number]
		walked := plan != nil
		if !walked {
			plan = &SourcePlan{Repository: reviewprovider.Repository{ID: repo}, Pull: reviewprovider.Pull{RepositoryID: repo, Number: number, State: "open", HeadSHA: stored.HeadSHA, BaseSHA: stored.BaseSHA, BaseRef: stored.BaseRef}}
		}
		if found || walked {
			result, err := evaluateCandidateLocalState(plan, plans, evaluate)
			if err != nil {
				return nil, err
			}
			if globalSourceHold(result.reason) {
				break // no walk gets past it
			}
			if result.state == "complete" || result.state == "held" && result.blockingReason != "parent_source_unavailable" {
				continue
			}
		}
		if retained, err := e.turnIntentRetained(ctx, tx, o, plan, revision, walked); err != nil {
			return nil, err
		} else if retained {
			continue
		}
		if unsettled = append(unsettled, number); first {
			break
		}
	}
	return unsettled, nil
}

// turnIntentRetained reports whether a PR that looks ready was already asked
// for on exactly these facts, so that automatic scheduling will not ask again.
func (e *Engine) turnIntentRetained(ctx context.Context, tx *sql.Tx, o Operation, plan *SourcePlan, revision int64, walked bool) (bool, error) {
	number := plan.Pull.Number
	basis, err := automaticPullBasisAtRevision(ctx, tx, o.ProjectID, number, o.Channel, revision)
	if err != nil {
		return false, err
	}
	var requested bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_automatic_selections WHERE project_id=? AND pull_number=? AND pull_basis_sha256=?)`, o.ProjectID, number, basis).Scan(&requested); err != nil || requested {
		return requested, err
	}
	if o.Channel == "hosted" {
		return e.continuationOwnsPull(ctx, tx, o.ProjectID, number)
	}
	if !walked {
		return false, nil
	}
	return partialCLIComparisonExists(ctx, tx, o.ProjectID, plan.Repository.ID, number, plan.Pull.HeadSHA, plan.Pull.BaseSHA, plan.Pull.BaseRef, plan.ParentSHA, plan.ParentPullNumber)
}

// walkAgainBasis decides whether planning walks facts again that were already
// walked, and is empty when it does not. The last walk of these facts decides:
//   - it was interrupted: walk again;
//   - it judged the PRs or picked one: walk again only while a PR in queue may
//     be ready but is unchecked, because something outside the planning basis
//     was settled since;
//   - it failed in a way that can pass by itself: walk again when a later
//     request took over its own retries, or 30 minutes after the last of them;
//   - it failed because access was refused or data is damaged: do not.
//
// Each walk of the same facts doubles the delay to the next, up to five minutes.
func (e *Engine) walkAgainBasis(ctx context.Context, tx *sql.Tx, project, channel, basis string, queue []int64) (string, error) {
	var last, state, reason, updated string
	walks := 0
	read := func(where string, args ...any) error {
		return tx.QueryRowContext(ctx, `SELECT s.id,s.state,s.reason,s.updated_at FROM review_automatic_selections a JOIN review_selections s ON s.id=a.selection_id WHERE a.project_id=? AND s.channel=? AND `+where, append([]any{project, channel}, args...)...).Scan(&last, &state, &reason, &updated)
	}
	const same = `project_id=? AND (basis_sha256=? OR settled_basis_sha256=?)`
	if err := tx.QueryRowContext(ctx, `SELECT count(*)-1 FROM review_automatic_selections WHERE `+same, project, basis, basis).Scan(&walks); err != nil || walks < 0 {
		return "", err
	}
	if err := read(`a.rowid=(SELECT max(rowid) FROM review_automatic_selections WHERE `+same+`)`, project, basis, basis); err != nil {
		return "", err
	}
	// An interrupted walk settles nothing, so follow those one by one.
	next := func() string {
		sum := sha256.Sum256([]byte("fc.walk-again/v1\x00" + basis + "\x00" + last))
		return hex.EncodeToString(sum[:])
	}
	for {
		err := read(`a.basis_sha256=?`, next())
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return "", err
		}
		walks++
	}
	delay := min(walkAgainDelay<<min(walks, 10), walkAgainDelayLimit)
	at, valid := attemptRecordedTime(updated)
	if !valid || schedulingNow(ctx).Before(at.Add(delay)) {
		return "", nil
	}
	switch walkEnding(state, reason) {
	case walkFailed:
		r, err := readRun(ctx, tx, project, last)
		if err != nil || !passingSourceFailure(reason) {
			return "", err
		}
		superseded := false
		if transientAutomaticSourceHold(r) {
			if superseded, err = automaticSourceSuperseded(ctx, tx, r); err != nil {
				return "", err
			}
		}
		if !superseded && schedulingNow(ctx).Before(at.Add(walkFailedDelay)) {
			return "", nil
		}
	case walkJudged:
		unchecked, err := e.unsettledAhead(ctx, tx, Operation{ProjectID: project, Channel: channel}, true)
		if err != nil || len(unchecked) == 0 || !slices.Contains(queue, unchecked[0]) {
			return "", err
		}
	}
	return next(), nil
}

type reviewTurn int

const (
	turnReady reviewTurn = iota
	turnWaits            // the slot stays free until the PRs ahead are checked
	turnSpent            // it waited long enough: go, and say what was skipped
)

// stopBlockedTurnWaits stops the clock of every slot whose waiting request can
// no longer be claimed, for example because of a cooldown or a pause. The time
// it already waited is kept.
func (e *Engine) stopBlockedTurnWaits(candidates []pendingSchedulingCandidate) {
	runnable := map[reviewLaneKey]bool{}
	for _, c := range candidates {
		if c.reason == ReviewOrderChangedReason {
			runnable[reviewLaneKey{c.project, c.channel}] = true
		}
	}
	e.reviewLanes.mu.Lock()
	defer e.reviewLanes.mu.Unlock()
	for key, lane := range e.reviewLanes.lanes {
		if !lane.seen.IsZero() && !runnable[key] {
			lane.seen = time.Time{}
			e.reviewLanes.lanes[key] = lane
		}
	}
}

// claimReviewTurn decides whether a queued request may take a free slot. Its
// caller has already ruled out an earlier runnable request, which always wins.
func (e *Engine) claimReviewTurn(ctx context.Context, tx *sql.Tx, o Operation, order []int64) (reviewTurn, error) {
	now, held := e.sampleExecutionTime(), false
	e.reviewLanes.update(o, func(l *reviewLane) {
		if held = now.Before(l.notBefore); held {
			l.seen = time.Time{} // spacing out releases is not checking time
		}
	})
	if held {
		return turnWaits, nil
	}
	unsettled, err := e.unsettledAhead(ctx, tx, o, true)
	if err != nil {
		return turnReady, err
	}
	turn := turnReady
	e.reviewLanes.update(o, func(l *reviewLane) {
		if len(unsettled) == 0 {
			// Only a request behind the PR that was waited for shows that the
			// wait is over; one ahead of it may simply use another free slot.
			if l.behind != 0 && slices.Index(order, l.behind) < slices.Index(order, o.PullNumber) {
				l.waited, l.behind = 0, 0
			}
			l.seen = time.Time{}
			return
		}
		l.behind = unsettled[0]
		if !l.seen.IsZero() {
			l.waited += min(max(now.Sub(l.seen), 0), reviewTurnSampleLimit)
		}
		if turn, l.seen = turnWaits, now; l.waited >= reviewTurnCheckLimit {
			turn, l.seen = turnSpent, time.Time{}
		}
	})
	return turn, nil
}

// reviewTurnStarted ends the slot's wait once a review took it. A review that
// did not wait may have used another free slot; the waiting one keeps its time.
func (e *Engine) reviewTurnStarted(o Operation, passed, slotLeft bool) {
	e.reviewLanes.update(o, func(l *reviewLane) {
		l.releases, l.notBefore = 0, time.Time{}
		if passed || !slotLeft {
			*l = reviewLane{}
		}
	})
}

// setTurnWait shows or clears a queued request's wait. Repeating either is free.
// Clearing it stops the slot's clock: something else blocks the slot.
func (e *Engine) setTurnWait(ctx context.Context, tx *sql.Tx, o Operation, waits bool) error {
	if !waits && o.Reason == ReviewOrderChangedReason {
		e.reviewLanes.update(o, func(l *reviewLane) { l.seen = time.Time{} })
	}
	if waits == (o.Reason == ReviewOrderChangedReason) {
		return nil
	}
	at, err := attemptRecordingStamp(ctx, tx, o, nil, e.sampleAttemptTime())
	if err != nil {
		return err
	}
	reason := ""
	if waits {
		reason = ReviewOrderChangedReason
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_operations SET reason=?,revision=revision+1,updated_at=? WHERE id=?`, reason, at, o.ID); err != nil {
		return err
	}
	return core.AppendEvent(ctx, tx, core.Scope{ProjectID: o.ProjectID, PrincipalID: o.ActorID, WorkerID: o.WorkerID}, "review.operation_updated", o.ID, o.Revision+1, struct{}{})
}

// planReviewsNow brings the next ordinary planning pass forward.
func (e *Engine) planReviewsNow() {
	e.planNow.Store(true)
	select {
	case e.runWake <- struct{}{}:
	default:
	}
}

// keepReviewTurn repeats the decision for a request that is being prepared:
// before it asks the provider for an allowance and in the write that admits it.
// If it is no longer next, the unused preparation is released in this same
// write and kept is false. skipped lists the PRs it was let past unchecked.
func (e *Engine) keepReviewTurn(ctx context.Context, tx *sql.Tx, a Attempt, o Operation) (skipped []int64, kept bool, err error) {
	c, _, err := readConfiguration(ctx, tx, o.ProjectID)
	if err != nil {
		return nil, false, err
	}
	order, err := orderedConfiguredQueue(ctx, tx, o.ProjectID, c)
	if err != nil || slices.Index(order, o.PullNumber) < 1 {
		return nil, err == nil, err
	}
	earlier, err := e.earlierQueuedReviewIntentsInOrder(ctx, tx, o, order, 1, func(ctx context.Context, tx *sql.Tx, earlier Operation) (bool, error) {
		// This request's own binding is checked by the caller.
		if earlier.ID == o.ID {
			return true, nil
		}
		return e.hostedPriorityBinding(ctx, tx, earlier)
	})
	if err != nil {
		return nil, false, err
	}
	if len(earlier) == 0 {
		spent := o.Reason == ReviewOrderChangedReason // let through when it was claimed
		unsettled, err := e.unsettledAhead(ctx, tx, o, !spent)
		if err != nil || spent || len(unsettled) == 0 {
			return unsettled, err == nil, err
		}
	}
	if o.Channel == "cli" {
		// The PR ahead can use another free account; both reviews may run.
		capability := e.capabilities[c.CapabilityID]
		account, _, err := e.availableCLIAccount(ctx, tx, capability, capability.cliPooled(o.Channel), e.sampleExecutionTime(), o.ProjectID)
		if err != nil || account != "" {
			return nil, err == nil, err
		}
	}
	at, err := attemptRecordingStamp(ctx, tx, o, &a, e.sampleAttemptTime())
	if err != nil {
		return nil, false, err
	}
	a.State = "held"
	a.Revision++
	if _, err := tx.ExecContext(ctx, `UPDATE review_execution_attempts SET state=?,revision=? WHERE id=?`, a.State, a.Revision, a.ID); err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_operations SET state='queued',reason=?,attempt_id='',revision=revision+1,updated_at=? WHERE id=?`, ReviewOrderChangedReason, at, o.ID); err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM review_execution_reservations WHERE attempt_id=?`, a.ID); err != nil {
		return nil, false, err
	}
	if err := e.transitionRow(ctx, tx, a, ReviewOrderChangedReason, at); err != nil {
		return nil, false, err
	}
	return nil, false, core.AppendEvent(ctx, tx, core.Scope{ProjectID: o.ProjectID, PrincipalID: o.ActorID, WorkerID: o.WorkerID}, "review.operation_updated", o.ID, o.Revision+1, struct{}{})
}

// reviewTurnReleased follows a committed release: the caller must stop, and the
// PRs now ahead are checked at once.
func (e *Engine) reviewTurnReleased(o Operation) error {
	now := e.sampleExecutionTime()
	e.reviewLanes.update(o, func(l *reviewLane) {
		l.notBefore = now.Add(reviewTurnBackoff[min(l.releases, len(reviewTurnBackoff)-1)])
		l.releases++
	})
	e.planReviewsNow()
	e.notifyOperation(o.ID)
	return core.Fail(ReviewOrderChangedReason, "A pull request ahead in the queue goes first; this request stays queued and nothing was posted.", 409)
}

// recordSkippedPulls names, in the project's scheduling decisions, the PRs a
// started review was let past unchecked.
func (e *Engine) recordSkippedPulls(o Operation, skipped []int64) {
	if len(skipped) == 0 {
		return
	}
	slog.Warn("Review started before the pull requests ahead of it were checked", "project_id", o.ProjectID, "channel", o.Channel, "operation_id", o.ID, "pull_number", o.PullNumber, "unchecked", skipped)
	candidates := make([]SelectionCandidateDecision, 0, len(skipped)+1)
	for _, number := range skipped[:min(len(skipped), decisionCandidatesLimit-1)] {
		candidates = append(candidates, SelectionCandidateDecision{PullNumber: number, Outcome: "skipped", Reason: "queue_check_timed_out"})
	}
	candidates = append(candidates, SelectionCandidateDecision{PullNumber: o.PullNumber, HeadSHA: o.HeadSHA, Outcome: "started", Reason: "queue_check_timed_out"})
	at := time.Now()
	e.recordDecisionHistory(o.ProjectID, o.Channel, func(ctx context.Context, tx *sql.Tx) error {
		return writeSelectionDecision(ctx, tx, o.ProjectID, o.Channel, SelectionDecision{Phase: "automatic_plan", Outcome: "started_unchecked", Reason: "queue_check_timed_out", Candidates: candidates}, at)
	})
}
