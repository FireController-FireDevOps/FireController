package reviewprovider

import (
	"context"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

// namedWaitObservations keeps both independent reads within a single CI budget.
// It is intentionally not called from ordinary CI wait or lifecycle polling.
func (g *GitHub) namedWaitObservations(ctx context.Context, p namedWaitRequest) (CIObservation, CIObservation, error) {
	if ctx == nil || g == nil || !p.selector.Valid() || p.run < 1 || p.attempt < 1 || p.readerAccount < 1 ||
		!validRepositorySelector(p.target.Repository) || p.target.RepositoryID < 1 ||
		!validPullNumber(p.target.PullNumber) || !lowerCISHA(p.target.HeadSHA) || !lowerCISHA(p.target.BaseSHA) ||
		!lowerCISHA(p.merge) || p.merge == p.target.HeadSHA || p.merge == p.target.BaseSHA ||
		!validRequiredBranch(p.target.BaseRef) || !validRequiredBranch(p.gate) {
		return CIObservation{}, CIObservation{}, invalidSelector()
	}
	ctx, cancel := context.WithTimeout(ctx, CIObservationTimeout)
	defer cancel()
	if ok, err := g.namedWaitReaderMatches(ctx, p.readerAccount); err != nil || !ok {
		return CIObservation{}, CIObservation{}, err
	}
	first, err := g.namedWaitSnapshot(ctx, p)
	if err != nil {
		return CIObservation{}, CIObservation{}, err
	}
	if _, ok := namedWaitNativeFacts(first, p); !ok {
		return CIObservation{}, CIObservation{}, nil
	}
	last, err := g.namedWaitSnapshot(ctx, p)
	if err != nil {
		return CIObservation{}, CIObservation{}, err
	}
	if ok, err := g.namedWaitReaderMatches(ctx, p.readerAccount); err != nil || !ok {
		return CIObservation{}, CIObservation{}, err
	}
	if ctx.Err() != nil {
		return CIObservation{}, CIObservation{}, providerError("provider_unavailable", "The provider request was canceled.", 0, 0, false)
	}
	return first, last, nil
}

// CurrentActor uses the exact configured GitHub adapter's credential, not
// the PR/Actions actor. Until there is a typed installation-account contract,
// adapters which cannot prove a user principal cannot issue named watch proof.
func (g *GitHub) namedWaitReaderMatches(ctx context.Context, expected int64) (bool, error) {
	actor, err := g.CurrentActor(ctx)
	return err == nil && actor.ID == expected && actor.Kind == "User", err
}

func (g *GitHub) namedWaitSnapshot(ctx context.Context, p namedWaitRequest) (CIObservation, error) {
	// The normal initial authority path may reuse a short-lived cache.
	// This explicit qualification needs an actual fresh authority read.
	authority, err := g.RequiredCheckAuthority(ctx, p.target.Repository, p.gate)
	if err != nil {
		return CIObservation{}, err
	}
	o, err := g.observeCIWithInitialAuthority(ctx, p.target, p.gate, &authority, time.Time{})
	if err != nil {
		return CIObservation{}, err
	}
	// Discard partial diagnostics, especially if normal final rechecks found
	// candidate or authority movement. The raw results can still be populated.
	if o.State != o.Assessment.State || o.Reason != o.Assessment.Reason ||
		(o.State != "pending" && o.State != "failed" && o.State != "satisfied") ||
		o.Candidate == nil || !matchesCITarget(*o.Candidate, p.target) ||
		o.Candidate.MergeState != "verified" || o.Candidate.MergeSHA != p.merge || o.Actions == nil {
		return CIObservation{}, nil
	}
	if o, err = g.headKeyedNamedWaitEvidence(ctx, o); err != nil {
		return CIObservation{}, err
	}
	latest, err := latestNamedWaitRuns(*o.Actions, p.target)
	if err != nil {
		return CIObservation{}, err
	}
	finalize := func(selected ActionsHeadRun) (CIObservation, error) {
		current, err := g.RequiredCheckAuthority(ctx, p.target.Repository, p.gate)
		if err != nil {
			return CIObservation{}, err
		}
		if !sameCIAuthority(authority, current) {
			return CIObservation{}, nil
		}
		// The attempt read fences only its selected suite. Re-read the
		// bounded head inventory to detect a newer eligible suite without
		// treating the separate reads as one atomic provider snapshot.
		inventory, err := g.ActionsRunsForComparison(ctx, p.target, p.target.HeadSHA)
		if err != nil {
			return CIObservation{}, err
		}
		currentLatest, err := latestNamedWaitRuns(inventory, p.target)
		if err != nil {
			return CIObservation{}, err
		}
		// Preserve a current comparison hold even when the selected run is unchanged.
		if inventory.comparisonWorkflowHeld(selected.WorkflowID) {
			return CIObservation{}, nil
		}
		for _, run := range currentLatest.Runs {
			if run.WorkflowID != selected.WorkflowID {
				continue
			}
			// The head branch label is not a named-watch proof field.
			run.HeadBranch, selected.HeadBranch = "", ""
			if run != selected {
				return CIObservation{}, nil
			}
			// The inventory walks only head-keyed facts. Check the live
			// comparison last so a base movement during that walk
			// cannot leave an older exact merge eligible.
			candidate, err := g.PullCICandidate(ctx, p.target.Repository, p.target.RepositoryID, p.target.PullNumber, p.target.HeadSHA)
			if err != nil {
				return CIObservation{}, err
			}
			if !sameCICandidate(*o.Candidate, candidate) {
				return CIObservation{}, nil
			}
			return o, nil
		}
		return CIObservation{}, nil
	}
	for _, run := range latest.Runs {
		if run.WorkflowID != p.selector.WorkflowID || run.ID != p.run || run.RunAttempt != p.attempt ||
			run.Event != "pull_request" || !run.attributesNamedPull(p.target) {
			continue
		}
		for _, attempt := range o.Attempts {
			if matchingCIWorkflowAttempt(run, attempt) {
				return finalize(run)
			}
		}
		// A named watch can select a job that is not itself a required check.
		// At most one optional attempt is collected, in the opt-in path only.
		attempt, err := g.currentActionsAttempt(ctx, o.Actions.Repository, o.Actions.HeadSHA, run.CheckSuiteID, &run)
		if err != nil {
			return CIObservation{}, err
		}
		o.Attempts = append(o.Attempts, attempt)
		return finalize(run)
	}
	return CIObservation{}, nil
}

func (g *GitHub) observeActiveNamedWait(ctx context.Context, p namedWaitRequest) (activeNamedWaitProof, bool, error) {
	first, last, err := g.namedWaitObservations(ctx, p)
	if err != nil {
		return activeNamedWaitProof{}, false, err
	}
	proof, ok := qualifyActiveNamedWait(first, last, p)
	return proof, ok, nil
}

func (g *GitHub) observeSuccessfulNamedWait(ctx context.Context, p namedWaitRequest, identity namedWaitIdentity) (NamedWaitSuccess, bool, error) {
	if identity.job < 1 || identity.check < 1 || identity.suite < 1 {
		return NamedWaitSuccess{}, false, invalidSelector()
	}
	first, last, err := g.namedWaitObservations(ctx, p)
	if err != nil {
		return NamedWaitSuccess{}, false, err
	}
	proof, ok := qualifySuccessfulNamedWait(first, last, p, identity)
	if !ok {
		return NamedWaitSuccess{}, false, nil
	}
	// Mint only here, after independently authenticated before/after
	// collection and qualification, not in the pure fact classifier.
	r := proof.request
	exact := cimodel.NamedWatchIdentity{
		Repository: r.target.Repository, RepositoryID: r.target.RepositoryID, PullNumber: r.target.PullNumber,
		HeadSHA: r.target.HeadSHA, BaseSHA: r.target.BaseSHA, BaseRef: r.target.BaseRef, MergeSHA: r.merge, GateRef: r.gate,
		WorkflowID: r.selector.WorkflowID, JobName: r.selector.Name, RunID: r.run, Attempt: r.attempt, JobID: proof.identity.job,
		CheckName: r.checkName, CheckRunID: proof.identity.check, CheckSuiteID: proof.identity.suite, CheckAppID: r.checkApp, AccountID: r.readerAccount,
	}
	return NamedWaitSuccess{witness: &namedWaitSuccessWitness{exact: exact, observedAt: time.Now()}}, true, nil
}

// headKeyedNamedWaitEvidence keeps named-job evidence on the PR head, where
// GitHub records pull_request runs and their check runs. When the gate read
// selected test-merge results, the head's own results and runs replace them;
// attempts collected for the merge commit do not apply to the head.
func (g *GitHub) headKeyedNamedWaitEvidence(ctx context.Context, o CIObservation) (CIObservation, error) {
	if o.Selection == "head" && o.SelectedCommitSHA == o.Target.HeadSHA {
		return o, nil
	}
	results, err := g.CIResults(ctx, o.Target.Repository, o.Target.HeadSHA)
	if err != nil {
		return CIObservation{}, err
	}
	actions, err := g.ActionsRunsForComparison(ctx, o.Target, o.Target.HeadSHA)
	if err != nil {
		return CIObservation{}, err
	}
	results = actions.comparisonResults(results)
	o.Results, o.Actions, o.Attempts = &results, &actions, nil
	return o, nil
}
