package mergegate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type ReviewStore interface {
	MergeGateProject(context.Context, string) (reviewexec.MergeGateProject, error)
	MergeGateReviewReasons(context.Context, reviewexec.MergeGateProject, int64) ([]string, error)
	// MergeGateCIPassed: the coordinator vouched for this head's CI.
	MergeGateCIPassed(context.Context, string, int64, string) (bool, error)
	// MergeGateCIFailed: this head's CI was read as failed, which ends that
	// pass for good.
	MergeGateCIFailed(context.Context, string, int64, string) error
}

type Source interface {
	Repository(context.Context, int64) (reviewprovider.Repository, error)
	OpenMergeGatePulls(context.Context, reviewprovider.Repository) ([]reviewprovider.MergeGatePull, error)
	PullCICandidate(context.Context, string, int64, int64, string) (reviewprovider.CICandidate, error)
	ObserveMergeGateCI(context.Context, reviewprovider.CITarget, string, []reviewprovider.RequiredCheck, string, bool) (reviewprovider.CIObservation, error)
	RerunPullCI(ctx context.Context, repository, workflow string, number int64, head, base string) (bool, error)
}

type Publisher interface {
	Publish(context.Context, string, Check) error
}

type Project struct {
	ID           string
	Repository   string
	RepositoryID int64
	Branch       string
	NativeChecks []reviewprovider.RequiredCheck
	// AcceptPreviousBase lets an unchanged PR pass on GitHub's test merge
	// against an earlier base when GitHub has not regenerated it. Set it only
	// where the branch rule does not require PRs to be up to date.
	AcceptPreviousBase bool
	// ReviewRace runs the full race once a PR's reviews close (agreed 17 Dec
	// 2026). PRs into the branch run light checks until the gate's status on
	// their test merge starts with ReviewsClosed; the gate then reruns the PR's
	// newest ReviewRace.Workflow run so it selects the full race and reports
	// ReviewRace.Check. Empty Workflow turns it off.
	ReviewRace ReviewRace
}

type ReviewRace struct {
	Workflow string
	Check    string
}

// ReviewsClosed starts the gate's status text once every review obligation on
// a test merge is settled. CI reads it to choose the full race; see
// tools/ci/README.md#review-closed-race. It grants nothing by itself: the gate
// stays pending until the required checks pass on that exact merge.
const ReviewsClosed = "Reviews closed."

// maxReviewRaceReruns bounds reruns of one test merge, so a run that keeps
// choosing light (for example while GitHub serves an older status) cannot loop.
const maxReviewRaceReruns = 2

// Reconciler is owned by one sequential worker. Ledger tracks positive writes
// and ambiguous positive outcomes until the worker confirms their revocation.
type Reconciler struct {
	ledger    map[string]Check
	bases     map[string]string
	journal   string
	recovered bool
	// unrevoked: the last full pass failed and left an approval on GitHub, so
	// the next sweep asks for another pass.
	unrevoked bool
	// The review hold each front PR had in the last full pass, for ReviewChanged.
	project reviewexec.MergeGateProject
	reviews map[int64]string
	// failedCI holds the heads read as failed whose coordinator pass could not
	// be ended yet. Until it is, the pass must not count.
	failedCI map[string]bool
	// reruns counts review-race reruns per test merge in this process.
	reruns map[string]int
	// states is what the last full pass decided per front PR; nil once a pass
	// fails.
	states map[int64]reviewexec.MergeGateState
	// withdrawn hears which PRs lost their approval because their comparison
	// moved, before the pass that decides on them again.
	withdrawn func(context.Context, []int64)
}

// OnWithdrawn is configured before the first pass.
func (r *Reconciler) OnWithdrawn(hear func(context.Context, []int64)) { r.withdrawn = hear }

// States returns what the last full pass decided for each front PR, or nil when
// it did not finish.
func (r *Reconciler) States() map[int64]reviewexec.MergeGateState { return r.states }

func gateStates(inv inventory, decisions []pullDecision, statuses map[string]comparisonStatus) map[int64]reviewexec.MergeGateState {
	states := make(map[int64]reviewexec.MergeGateState, len(decisions))
	for _, d := range decisions {
		state := reviewexec.MergeGateState{Head: d.head, Base: inv.repo.DefaultBranch}
		text := strings.TrimPrefix(d.hold.message, holdText(d.number, ""))
		status, ok := statuses[d.check.SHA]
		switch {
		case d.hold.message != "" && d.hold.final:
			state.Refused = text
		case d.hold.message != "":
			state.Holding = text
		case ok && status.hold.message == "":
			state.Approved = true
		default:
			// Another PR on the same test merge holds it.
			state.Holding = status.hold.message
		}
		states[d.number] = state
	}
	return states
}

// withdraw revokes approvals whose comparison moved and reports the front PRs
// that lost one.
func (r *Reconciler) withdraw(ctx context.Context, publisher Publisher, inv inventory) ([]int64, error) {
	keep := r.current(inv)
	var lost []int64
	for _, pull := range inv.fronts {
		state, judged := r.states[pull.Number]
		if !judged || !state.Approved || state.Head != pull.HeadSHA {
			continue
		}
		basis := inv.bases[pull.Number]
		if !slices.ContainsFunc(slices.Collect(maps.Keys(r.ledger)), func(sha string) bool {
			return keep[sha] && slices.Contains(strings.Split(r.bases[sha], ","), basis)
		}) {
			lost = append(lost, pull.Number)
		}
	}
	if len(lost) > 0 && r.withdrawn != nil {
		r.withdrawn(ctx, lost)
	}
	return lost, r.revoke(ctx, publisher, inv.repo.FullName, keep)
}

const (
	pendingEvidence = "Waiting for this PR's reviews to finish and its CI to pass."
	unselected      = "FireController no longer has a current approval for this exact comparison."
	headFallback    = "The FireController decision is posted on GitHub's test-merge commit, not this head."
	headApproved    = "FireController review obligations are settled and native CI passed on this PR's verified test merge."
	headCIPassed    = "Reviews are settled. CI could not be read; the project's coordinator checked and passed this commit."
	comparisonClaim = "fc-merge-v2:"
)

// headCheck only supersedes a red head status posted before 12 Dec 2026, when
// the gate kept every queued head red. A head with no gate status blocks just
// the same: GitHub requires the test-merge status when one exists and
// otherwise shows the head's required context as expected (sandbox-checked
// with a ruleset, 12 Dec 2026). Pending also blocks if GitHub ever reads it.
func headCheck(repo int64, sha string) Check {
	return Check{SHA: sha, ExternalID: fmt.Sprintf("fc-head-v1:%d:%s", repo, sha), Summary: headFallback, OnlyExisting: true}
}

func comparisonCheck(repo int64, sha string) Check {
	return Check{SHA: sha, ExternalID: fmt.Sprintf("%s%d:%s", comparisonClaim, repo, sha), Summary: pendingEvidence}
}

func targetFor(repo reviewprovider.Repository, pull reviewprovider.MergeGatePull) reviewprovider.CITarget {
	return reviewprovider.CITarget{RepositoryID: repo.ID, PullNumber: pull.Number, Repository: repo.FullName, HeadSHA: pull.HeadSHA, BaseSHA: pull.BaseSHA, BaseRef: pull.BaseRef}
}

func samePull(candidate reviewprovider.CICandidate, target reviewprovider.CITarget) bool {
	return candidate.RepositoryID == target.RepositoryID && candidate.Repository == target.Repository &&
		candidate.PullNumber == target.PullNumber && candidate.HeadSHA == target.HeadSHA && candidate.BaseRef == target.BaseRef
}

func exactMerge(candidate reviewprovider.CICandidate, target reviewprovider.CITarget) bool {
	return samePull(candidate, target) && candidate.State == "complete" && candidate.MergeState == "verified" &&
		candidate.MergeSHA != "" && target.BaseSHA != "" && candidate.MergeBaseParentSHA == target.BaseSHA
}

type pullDecision struct {
	number int64
	head   string
	check  Check
	hold   gateHold
	basis  string
	// review is the PR's review hold, nil when the pass never read it.
	review *string
	// ciPassed: CI could not be read and the coordinator passed this head.
	ciPassed bool
	// ciFailed: this head's CI was read and a required check has failed.
	ciFailed bool
	// raceMissing: reviews are settled, every run on the merge has finished
	// and the review-race check has never reported on it.
	raceMissing bool
	base        string
	// sameContent: check's merge is on an earlier base and counts only because
	// its content was proven the same as a merge on the live base read then.
	// It is never set when the project accepts an earlier base as such.
	sameContent bool
}

type gateHold struct {
	message string
	failed  bool
	// settled: the hold is about CI only; every review obligation is settled.
	settled bool
	// final: something is wrong or open on the PR, so passing again needs
	// somebody to act. Any other hold can clear by itself.
	final bool
}

func pullBasis(project reviewexec.MergeGateProject, cfg Project, pull reviewprovider.MergeGatePull) string {
	pull.MergeHint = ""
	data, err := json.Marshal(struct {
		ConfigRevision int64
		PolicyRevision int64
		Checks         []reviewprovider.RequiredCheck
		PreviousBase   bool
		Pull           reviewprovider.MergeGatePull
	}{project.ConfigurationRevision, project.PolicyRevision, cfg.NativeChecks, cfg.AcceptPreviousBase, pull})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func reviewHold(ctx context.Context, store ReviewStore, project reviewexec.MergeGateProject, number int64) gateHold {
	reasons, err := store.MergeGateReviewReasons(ctx, project, number)
	if err != nil {
		return gateHold{message: holdText(number, reviewsUnread)}
	}
	if len(reasons) == 0 {
		return gateHold{}
	}

	text, failed := reviewexec.MergeGateHoldText(reasons)
	// A configuration change clears by itself on a later pass.
	final := slices.ContainsFunc(reasons, func(reason string) bool {
		return reason != "review_configuration_changed"
	})
	return gateHold{message: holdText(number, text), failed: failed, final: final}
}

// mergeContentProver is optional: a source without it keeps the strict hold.
type mergeContentProver interface {
	SameMergeContent(context.Context, reviewprovider.CICandidate) (bool, error)
}

// sameMergeContent reports whether GitHub's older test merge is provably the
// same comparison as one on the live base (see reviewprovider.SameMergeContent).
func sameMergeContent(ctx context.Context, source Source, candidate reviewprovider.CICandidate) (bool, error) {
	prover, ok := source.(mergeContentProver)
	if !ok {
		return false, nil
	}
	return prover.SameMergeContent(ctx, candidate)
}

// onEarlierBase reports GitHub's attributable test merge on a base the PR's
// branch has since left.
func onEarlierBase(candidate reviewprovider.CICandidate) bool {
	return candidate.State == "unproven" && candidate.Reason == "ci_merge_base_mismatch" && candidate.MergeBaseMismatch != nil
}

// mergeRead is one read of the test merge the gate may judge a PR on.
type mergeRead struct {
	candidate reviewprovider.CICandidate
	target    reviewprovider.CITarget
	// matches: the PR is the one selected; unread: GitHub could not be read.
	matches, unread bool
	// previousBase: the merge is on an earlier base and stands in for one on
	// the live base. sameContent: only because its content was proven the same
	// for the live base of this read, not because the project accepts it.
	previousBase, sameContent bool
}

func readMerge(ctx context.Context, inv inventory, config Project, pull reviewprovider.MergeGatePull) mergeRead {
	m := mergeRead{target: targetFor(inv.repo, pull)}
	candidate, err := inv.source.PullCICandidate(ctx, m.target.Repository, m.target.RepositoryID, m.target.PullNumber, m.target.HeadSHA)
	m.unread = err != nil
	m.matches = err == nil && samePull(candidate, m.target) && candidate.BaseSHA == m.target.BaseSHA
	if m.matches && onEarlierBase(candidate) {
		if !config.AcceptPreviousBase {
			m.sameContent, err = sameMergeContent(ctx, inv.source, candidate)
			m.sameContent, m.unread = m.sameContent && err == nil, err != nil
		}
		if config.AcceptPreviousBase || m.sameContent {
			// GitHub still offers its test merge on an earlier base and says the
			// PR has no conflicts. Judge that exact merge instead of waiting for
			// a regeneration that only a push reliably triggers. Without the
			// project's switch, only when that merge provably has the content a
			// merge on the live base would have.
			candidate, m.previousBase = reviewprovider.PreviousBaseMerge(candidate), true
		}
	}
	// GitHub can cache a PR's base SHA even after regenerating its test merge.
	// The candidate verifies the real base with independent branch reads.
	m.candidate, m.target.BaseSHA = candidate, candidate.MergeBaseParentSHA
	return m
}

func (m mergeRead) usable() bool { return m.matches && !m.unread && exactMerge(m.candidate, m.target) }

// hold says why the merge that was read can't be judged.
func (m mergeRead) hold(pull reviewprovider.MergeGatePull) gateHold {
	if m.matches && !m.unread && onEarlierBase(m.candidate) {
		return gateHold{message: holdText(pull.Number, "GitHub last tested merging it into an older "+pull.BaseRef+"; a new push updates that")}
	}
	matches := m.matches && !m.unread
	return gateHold{message: holdText(pull.Number, mergeText(m.candidate, matches, pull.BaseRef)), final: matches && m.candidate.MergeState == "conflicting"}
}

// recheckMerge reads the merge again just before an approval is published when
// no CI read has confirmed it since it was judged: the branch may have moved.
// The merge and its base parent must be the ones judged, on terms that hold
// for the live base as it is now.
func recheckMerge(ctx context.Context, inv inventory, config Project, pull reviewprovider.MergeGatePull, d pullDecision) gateHold {
	m := readMerge(ctx, inv, config, pull)
	switch {
	case !m.usable():
		return m.hold(pull)
	case m.candidate.MergeSHA != d.check.SHA || m.candidate.MergeBaseParentSHA != d.base:
		return gateHold{message: holdText(pull.Number, ciMoved)}
	}
	return gateHold{}
}

func evaluate(ctx context.Context, store ReviewStore, inv inventory, config Project, pull reviewprovider.MergeGatePull) pullDecision {
	d := pullDecision{number: pull.Number, head: pull.HeadSHA, basis: inv.bases[pull.Number]}
	m := readMerge(ctx, inv, config, pull)
	target := m.target
	if !m.usable() {
		d.hold = m.hold(pull)
		if m.matches && onEarlierBase(m.candidate) {
			// Only the provider's stable PR and commit-object reads can attribute
			// a previous-base test merge. They do not authorize CI credit.
			d.check = comparisonCheck(inv.repo.ID, m.candidate.MergeBaseMismatch.MergeSHA)
		} else if pull.MergeHint != "" && pull.MergeHint != pull.HeadSHA {
			// A bare inventory hint can only revoke a status we already own.
			d.check = comparisonCheck(inv.repo.ID, pull.MergeHint)
			d.check.OnlyExisting = true
		}
		return d
	}
	d.sameContent = m.sameContent
	sha := m.candidate.MergeSHA
	d.check, d.base = comparisonCheck(inv.repo.ID, sha), target.BaseSHA
	d.hold = reviewHold(ctx, store, inv.project, pull.Number)
	d.review = new(d.hold.message)
	if d.hold.message != "" {
		return d
	}
	proof, err := inv.source.ObserveMergeGateCI(ctx, target, config.Branch, config.NativeChecks, CheckName, m.previousBase)
	d.ciFailed = proof.Target == target && failedCI(proof)
	if err != nil || proof.Target != target || proof.Candidate == nil ||
		!exactMerge(*proof.Candidate, target) || proof.Candidate.MergeSHA != sha {
		if d.ciPassed = err != nil && unreadCI(proof) && ciPassed(ctx, store, inv.project, pull); !d.ciPassed {
			text := ciMoved
			if err != nil {
				text = ciUnread
			}
			d.hold = gateHold{message: holdText(pull.Number, text), settled: true}
		}
		return d
	}
	switch {
	case proof.State == "satisfied":
	case d.ciFailed:
		d.hold = gateHold{message: holdText(pull.Number, ciFailedText(proof)), failed: true, final: true}
	case proof.State == "pending" || reviewexec.CIWaitingForRequiredWorkflow(proof):
		d.hold = gateHold{message: holdText(pull.Number, ciWaitingText(proof))}
	case unreadCI(proof) && ciPassed(ctx, store, inv.project, pull):
		d.ciPassed = true
	default:
		d.hold = gateHold{message: holdText(pull.Number, ciUnsettledText(proof))}
		d.raceMissing = config.ReviewRace.Workflow != "" && slices.ContainsFunc(proof.Assessment.Checks, func(check reviewprovider.RequiredCIAssessmentCheck) bool {
			return check.Context == config.ReviewRace.Check && check.Reason == "ci_required_check_missing"
		})
	}
	d.hold.settled = true
	return d
}

func failedCI(proof reviewprovider.CIObservation) bool {
	return proof.State == "failed" || slices.ContainsFunc(proof.Assessment.Checks, func(check reviewprovider.RequiredCIAssessmentCheck) bool {
		return check.State == "failed"
	})
}

// endFailedPass ends the coordinator's pass for a head whose CI was read as
// failed, so the next unreadable read can't approve it again. A write that
// fails is tried again on every pass, and the head stays held meanwhile.
func (r *Reconciler) endFailedPass(ctx context.Context, store ReviewStore, project string, d *pullDecision) {
	key := fmt.Sprintf("%d@%s", d.number, d.head)
	if !d.ciFailed && !r.failedCI[key] {
		return
	}
	if d.ciPassed {
		d.ciPassed, d.hold = false, gateHold{message: holdText(d.number, ciPassEnded), settled: true, final: true}
	}
	if err := store.MergeGateCIFailed(ctx, project, d.number, d.head); err != nil {
		if r.failedCI == nil {
			r.failedCI = map[string]bool{}
		}
		r.failedCI[key] = true
		return
	}
	delete(r.failedCI, key)
}

// unreadCI reports CI the reader could not judge. A required check that was
// read and has failed, is still running or never reported is not unread, nor
// are results that moved during the read, so the coordinator's pass cannot
// stand in for them.
func unreadCI(proof reviewprovider.CIObservation) bool {
	return proof.State != "failed" && proof.State != "pending" && proof.Reason != "ci_observation_changed" && !slices.ContainsFunc(proof.Assessment.Checks, func(check reviewprovider.RequiredCIAssessmentCheck) bool {
		return check.State == "failed" || check.State == "pending" || check.Reason == "ci_required_check_missing" || check.Reason == "ci_current_check_missing"
	})
}

func ciPassed(ctx context.Context, store ReviewStore, project reviewexec.MergeGateProject, pull reviewprovider.MergeGatePull) bool {
	passed, err := store.MergeGateCIPassed(ctx, project.ProjectID, pull.Number, pull.HeadSHA)
	return err == nil && passed
}

// Reconcile approves front PRs based on their review lanes and native CI.
// GitHub receives one status per verified test-merge SHA.
func (r *Reconciler) Reconcile(ctx context.Context, store ReviewStore, sources func(string) Source, publisher Publisher, config Project) (err error) {
	if r.ledger == nil {
		r.ledger = map[string]Check{}
		r.bases = map[string]string{}
	}
	// Use the live caller's budget for revocation after a bounded read pass.
	defer func() {
		if err != nil {
			r.states = nil
			err = errors.Join(err, r.revoke(ctx, publisher, config.Repository, nil))
		}
		r.unrevoked = err != nil && len(r.ledger) > 0
	}()
	readCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	inv, err := readInventory(readCtx, store, sources, config)
	if err != nil {
		return err
	}
	if _, err := r.withdraw(ctx, publisher, inv); err != nil {
		return err
	}
	r.recovered = false
	decisions := make([]pullDecision, 0, len(inv.fronts))
	for _, pull := range inv.fronts {
		decisions = append(decisions, evaluate(readCtx, store, inv, config, pull))
	}
	for i := range decisions {
		d := &decisions[i]
		r.endFailedPass(readCtx, store, inv.project.ProjectID, d)
		if d.hold.message == "" {
			d.hold = reviewHold(readCtx, store, inv.project, d.number)
			d.review = new(d.hold.message)
		}
		// A CI read that passed has read the merge again, but its proof of the
		// same content is for the live base before it. A coordinator's pass
		// stands in for a CI read that may have confirmed nothing.
		if d.hold.message == "" && (d.sameContent || d.ciPassed) {
			d.hold = recheckMerge(readCtx, inv, config, inv.fronts[i], *d)
		}
	}
	if readCtx.Err() != nil {
		return readCtx.Err()
	}
	holdSharedCommits(inv, decisions)
	r.project, r.reviews = inv.project, make(map[int64]string, len(decisions))
	for _, d := range decisions {
		if d.review != nil {
			r.reviews[d.number] = *d.review
		}
	}
	statuses := comparisonStatuses(decisions)
	heads := approvedHeads(decisions, statuses)
	keep := make(map[string]bool, len(statuses)+len(heads))
	for sha, status := range statuses {
		keep[sha] = status.hold.message == "" && r.ledger[sha].ExternalID == status.check.ExternalID &&
			r.bases[sha] == strings.Join(status.bases, ",")
	}
	for sha, bases := range heads {
		keep[sha] = r.ledger[sha].ExternalID == headCheck(inv.repo.ID, sha).ExternalID && r.bases[sha] == strings.Join(bases, ",")
	}
	if err := r.revoke(ctx, publisher, inv.repo.FullName, keep); err != nil {
		return err
	}
	if err := retireUnselected(ctx, publisher, inv, statuses, heads); err != nil {
		return err
	}
	for _, status := range statuses {
		check := status.check
		if status.hold.message != "" {
			check.Summary = "Held: " + status.hold.message + "."
			if !status.unsettled {
				check.Summary = ReviewsClosed + " " + check.Summary
			}
			if status.hold.failed {
				check.Conclusion = "failure"
			}
			if err := publisher.Publish(ctx, inv.repo.FullName, check); err != nil {
				return err
			}
		}
	}
	for sha, status := range statuses {
		if status.hold.message != "" {
			continue
		}
		check := status.check
		if !keep[sha] {
			// Establish ownership with a confirmed, blocking pending status
			// before a success can have an ambiguous provider outcome.
			if err := publisher.Publish(ctx, inv.repo.FullName, check); err != nil {
				return err
			}
		}
		check.Conclusion = "success"
		check.Summary = fmt.Sprintf("FireController review obligations are settled and #%d passed native CI.", status.firstPR)
		if status.ciPassed {
			check.Summary = fmt.Sprintf("Reviews are settled. #%d's CI could not be read; the project's coordinator checked and passed it.", status.firstPR)
		} else if len(status.bases) > 1 {
			check.Summary = "FireController review lanes are complete and native CI passed for the PRs using this test merge."
		}
		if err := r.remember(check, strings.Join(status.bases, ",")); err != nil {
			return err
		}
		if err := publisher.Publish(ctx, inv.repo.FullName, check); err != nil {
			return err
		}
	}
	r.rerunReviewRace(ctx, inv, config, decisions, statuses)
	// A ruleset's required status is checked on the PR head when GitHub merges,
	// even though its merge box reads the test merge. Without this the merge is
	// refused with the gate "expected" while the test merge shows success.
	for sha, bases := range heads {
		check := headCheck(inv.repo.ID, sha)
		check.OnlyExisting = false
		if !keep[sha] {
			check.Summary = pendingEvidence
			if err := publisher.Publish(ctx, inv.repo.FullName, check); err != nil {
				return err
			}
		}
		check.Conclusion, check.Summary = "success", headApproved
		if slices.ContainsFunc(decisions, func(d pullDecision) bool { return d.head == sha && d.ciPassed }) {
			check.Summary = headCIPassed
		}
		if err := r.remember(check, strings.Join(bases, ",")); err != nil {
			return err
		}
		if err := publisher.Publish(ctx, inv.repo.FullName, check); err != nil {
			return err
		}
	}
	r.states = gateStates(inv, decisions, statuses)
	return nil
}

// approvedHeads maps each passing front PR's head to the bases approved with
// it. The basis covers head, base and configuration, so any change revokes it.
// A head that is also a judged test merge keeps that merge's one status.
func approvedHeads(decisions []pullDecision, statuses map[string]comparisonStatus) map[string][]string {
	heads := make(map[string][]string)
	for _, d := range decisions {
		if status, ok := statuses[d.check.SHA]; d.check.SHA != "" && d.head != "" && d.hold.message == "" &&
			ok && status.hold.message == "" && statuses[d.head].check.SHA == "" {
			heads[d.head] = append(heads[d.head], d.basis)
		}
	}
	return heads
}

// holdSharedCommits holds a passing PR while another open PR into the default
// branch could use its success without qualifying itself. GitHub keeps one
// status per commit, and checks a PR's head when its test merge has none, so
// every PR whose head or test merge is a commit must pass before it does.
// Queued PRs on one test merge share that merge's combined result instead.
func holdSharedCommits(inv inventory, decisions []pullDecision) {
	passing := make(map[int64]bool, len(decisions))
	merges := make(map[int64]string, len(decisions))
	for _, d := range decisions {
		passing[d.number], merges[d.number] = d.hold.message == "" && d.check.SHA != "", d.check.SHA
	}
	// A PR held here can itself share a commit with another one.
	for changed := true; changed; {
		changed = false
		for i := range decisions {
			d := &decisions[i]
			if !passing[d.number] {
				continue
			}
			for _, other := range inv.pulls {
				if other.Number == d.number || other.BaseRef != inv.repo.DefaultBranch || passing[other.Number] ||
					merges[other.Number] == d.check.SHA || merges[other.Number] != d.head && !usesCommit(other, d.head) && !usesCommit(other, d.check.SHA) {
					continue
				}
				_, queued := inv.bases[other.Number]
				text := fmt.Sprintf("#%d has the same commit and hasn't passed yet", other.Number)
				if !queued {
					text = fmt.Sprintf("#%d has the same commit but isn't queued for review; close it or add it to the queue", other.Number)
				}
				d.hold = gateHold{message: holdText(d.number, text), settled: true, final: !queued}
				passing[d.number], changed = false, true
				break
			}
		}
	}
}

// usesCommit reports whether GitHub can read the status on sha for this PR.
func usesCommit(pull reviewprovider.MergeGatePull, sha string) bool {
	return sha != "" && (pull.HeadSHA == sha || pull.MergeHint == sha)
}

type comparisonStatus struct {
	check   Check
	firstPR int64
	bases   []string
	hold    gateHold
	// ciPassed: some PR on this merge relies on the coordinator's CI pass.
	ciPassed bool
	// unsettled: some PR on this merge still has review obligations.
	unsettled bool
}

// GitHub stores one status per SHA and context. One PR's passing result
// cannot overwrite another front PR's review or CI failure on the same SHA.
func comparisonStatuses(decisions []pullDecision) map[string]comparisonStatus {
	statuses := make(map[string]comparisonStatus)
	for _, d := range decisions {
		sha := d.check.SHA
		if sha == "" {
			continue
		}
		status, ok := statuses[sha]
		if !ok {
			status.check, status.firstPR = d.check, d.number
		}
		status.check.OnlyExisting = status.check.OnlyExisting && d.check.OnlyExisting
		status.bases = append(status.bases, d.basis)
		status.ciPassed = status.ciPassed || d.ciPassed
		status.unsettled = status.unsettled || d.hold.message != "" && !d.hold.settled
		if status.hold.message == "" || d.hold.failed && !status.hold.failed {
			status.hold = d.hold
		}
		statuses[sha] = status
	}
	// A passing PR whose head is a judged test merge uses that merge's status.
	for _, d := range decisions {
		if status, ok := statuses[d.head]; ok && d.hold.message == "" && !slices.Contains(status.bases, d.basis) {
			status.bases = append(status.bases, d.basis)
			statuses[d.head] = status
		}
	}
	return statuses
}

func retireUnselected(ctx context.Context, publisher Publisher, inv inventory, statuses map[string]comparisonStatus, approved map[string][]string) error {
	heads := make(map[string]bool)
	for _, pull := range inv.pulls {
		var check Check
		if _, queued := inv.bases[pull.Number]; queued {
			if heads[pull.HeadSHA] {
				continue
			}
			heads[pull.HeadSHA] = true
			check = headCheck(inv.repo.ID, pull.HeadSHA)
		} else {
			if pull.MergeHint == "" || pull.MergeHint == pull.HeadSHA {
				continue
			}
			check = comparisonCheck(inv.repo.ID, pull.MergeHint)
			check.OnlyExisting, check.Summary = true, unselected
		}
		if _, selected := statuses[check.SHA]; selected {
			continue
		}
		if _, ok := approved[check.SHA]; ok {
			continue
		}
		if err := publisher.Publish(ctx, inv.repo.FullName, check); errors.Is(err, errForeignStatus) {
			// The latest status here is somebody else's, so there is no approval
			// of ours to take back. It must not hold the PRs this pass judged.
			slog.WarnContext(ctx, "merge gate left another account's status in place", "repository", inv.repo.FullName, "commit", check.SHA)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// inventory is one read of the open-PR source facts. It spends no CI or
// review-state requests.
type inventory struct {
	project reviewexec.MergeGateProject
	source  Source
	repo    reviewprovider.Repository
	pulls   []reviewprovider.MergeGatePull
	fronts  []reviewprovider.MergeGatePull
	bases   map[int64]string
}

func readInventory(ctx context.Context, store ReviewStore, sources func(string) Source, config Project) (inventory, error) {
	project, err := store.MergeGateProject(ctx, config.ID)
	if err != nil {
		return inventory{}, err
	}
	if project.RepositoryID != config.RepositoryID {
		return inventory{}, errors.New("merge gate project repository changed")
	}
	source := sources(project.Configuration.CapabilityID)
	if source == nil {
		return inventory{}, errors.New("merge gate source reader is unavailable")
	}
	repo, err := source.Repository(ctx, project.RepositoryID)
	if err != nil {
		return inventory{}, err
	}
	if repo.ID != project.RepositoryID || repo.FullName != config.Repository || repo.DefaultBranch != config.Branch {
		return inventory{}, errors.New("merge gate project repository or default branch changed")
	}
	pulls, err := source.OpenMergeGatePulls(ctx, repo)
	if err != nil {
		return inventory{}, err
	}
	slices.SortFunc(pulls, func(a, b reviewprovider.MergeGatePull) int { return cmp.Compare(a.Number, b.Number) })
	inv := inventory{project: project, source: source, repo: repo, pulls: pulls, bases: make(map[int64]string)}
	for _, pull := range pulls {
		if pull.BaseRef == repo.DefaultBranch && slices.Contains(project.Configuration.Queue, pull.Number) {
			inv.fronts = append(inv.fronts, pull)
			inv.bases[pull.Number] = pullBasis(project, config, pull)
		}
	}
	return inv, nil
}

// current marks approvals whose published comparisons still have all their
// approved bases. Any other PR into the default branch that could use that
// commit's success requires a fresh pass.
func (r *Reconciler) current(inv inventory) map[string]bool {
	current := make(map[string]bool, len(inv.bases))
	for _, basis := range inv.bases {
		current[basis] = true
	}
	keep := make(map[string]bool, len(r.ledger))
	for sha := range r.ledger {
		bases := strings.Split(r.bases[sha], ",")
		keep[sha] = !slices.ContainsFunc(bases, func(basis string) bool { return !current[basis] }) &&
			!slices.ContainsFunc(inv.pulls, func(pull reviewprovider.MergeGatePull) bool {
				return pull.BaseRef == inv.repo.DefaultBranch && usesCommit(pull, sha) && !slices.Contains(bases, inv.bases[pull.Number])
			})
	}
	return keep
}

// Sweep revokes approvals whose basis changed since publication, such as a
// front PR that was force-pushed or retargeted. It reads only the inventory,
// so the daemon runs it between full proof passes to shorten the window in
// which GitHub keeps a stale success. It spends nothing while no approval is
// published.
//
// refresh reports that GitHub regenerated the test merge of an approved,
// otherwise unchanged front PR: the success sits on the old merge commit and
// GitHub refuses the merge until a full pass publishes on the new one. It also
// reports a front PR that lost its approval because its base branch moved, and
// a failed pass that could not take every approval back. The
// caller should run that pass now instead of at its next scheduled time.
func (r *Reconciler) Sweep(ctx context.Context, store ReviewStore, sources func(string) Source, publisher Publisher, config Project) (refresh bool, err error) {
	if r.unrevoked {
		return true, nil
	}
	if len(r.ledger) == 0 || r.recovered {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	inv, err := readInventory(readCtx, store, sources, config)
	if err != nil {
		return false, errors.Join(err, r.revoke(ctx, publisher, config.Repository, nil))
	}
	lost, err := r.withdraw(ctx, publisher, inv)
	if err != nil {
		return false, err
	}
	return len(lost) > 0 || r.mergeMoved(inv), nil
}

// ReviewChanged reports whether a front PR's review hold differs from the last
// full pass, such as after a finding was routed to it or settled. It reads only
// FireController's own records, so the caller spends GitHub requests on a full
// pass only when the published status would change.
func (r *Reconciler) ReviewChanged(ctx context.Context, store ReviewStore) bool {
	for number, last := range r.reviews {
		if reviewHold(ctx, store, r.project, number).message != last {
			return true
		}
	}
	return false
}

// mergeMoved reports a front PR whose approved basis is still current while
// GitHub's test merge for it is a commit the gate has not approved.
func (r *Reconciler) mergeMoved(inv inventory) bool {
	approved := make(map[string]bool)
	for sha := range r.ledger {
		for _, basis := range strings.Split(r.bases[sha], ",") {
			approved[basis] = true
		}
	}
	for _, pull := range inv.fronts {
		if _, published := r.ledger[pull.MergeHint]; pull.MergeHint != "" && pull.MergeHint != pull.HeadSHA &&
			!published && approved[inv.bases[pull.Number]] {
			return true
		}
	}
	return false
}

func (r *Reconciler) Revoke(ctx context.Context, publisher Publisher, repository string) error {
	return r.revoke(ctx, publisher, repository, nil)
}

func (r *Reconciler) revoke(ctx context.Context, publisher Publisher, repo string, keep map[string]bool) error {
	var failures []error
	changed := false
	for sha, check := range r.ledger {
		if keep[sha] {
			continue
		}
		check.Conclusion, check.Summary, check.OnlyExisting = "", unselected, true
		err := publisher.Publish(ctx, repo, check)
		if errors.Is(err, errForeignStatus) {
			// Somebody else's status has replaced ours, so there is no approval
			// left to take back. Failing here would hold every other PR for good.
			slog.WarnContext(ctx, "merge gate left another account's status in place", "repository", repo, "commit", sha)
			err = nil
		}
		if err != nil {
			failures = append(failures, err)
		} else {
			delete(r.ledger, sha)
			delete(r.bases, sha)
			changed = true
		}
	}
	if changed {
		failures = append(failures, r.save())
	}
	return errors.Join(failures...)
}

// rerunReviewRace reruns the newest CI run of each front PR whose reviews are
// settled but whose test merge never ran the full race, after the gate status
// saying so is published. A refused rerun is left for the next pass.
func (r *Reconciler) rerunReviewRace(ctx context.Context, inv inventory, config Project, decisions []pullDecision, statuses map[string]comparisonStatus) {
	if config.ReviewRace.Workflow == "" {
		return
	}
	if r.reruns == nil {
		r.reruns = map[string]int{}
	}
	for i := range decisions {
		d := &decisions[i]
		status, ok := statuses[d.check.SHA]
		if !d.raceMissing || !ok || status.unsettled || status.hold.failed || r.reruns[d.check.SHA] >= maxReviewRaceReruns {
			continue
		}
		started, err := inv.source.RerunPullCI(ctx, inv.repo.FullName, config.ReviewRace.Workflow, d.number, d.head, d.base)
		if errors.Is(err, reviewprovider.ErrNoFullCIRun) {
			// The review-closed signal is already published. Tell the waiting
			// worker what can start CI, without spending a rerun.
			d.hold.message = holdText(d.number, "no CI run matches this head and base. Push a new commit to start CI")
			if last := r.states[d.number]; last.Head != d.head || last.Holding == "" || holdText(d.number, last.Holding) != d.hold.message {
				slog.WarnContext(ctx, "review-closed race has no matching CI run", "pull", d.number, "head", d.head, "base", d.base)
			}
			continue
		}
		if err != nil {
			slog.WarnContext(ctx, "merge gate could not rerun CI for the review-closed race", "pull", d.number, "error", err)
			continue
		}
		if started {
			r.reruns[d.check.SHA]++
		}
	}
}
