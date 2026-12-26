package reviewprovider

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

// NamedWaitRegistration is a sealed, single-use witness that a named current
// pull-request attempt was running under the configured server reader.
type NamedWaitRegistration struct{ witness *namedWaitRegistrationWitness }
type namedWaitRegistrationWitness struct {
	exact cimodel.NamedWatchIdentity
	at    time.Time
	used  atomic.Bool
}

func (r NamedWaitRegistration) ConsumeExact(expected cimodel.NamedWatchIdentity) bool {
	if r.witness == nil || r.witness.exact != expected {
		return false
	}
	return claimFreshNamedWait(&r.witness.used, r.witness.at, time.Since)
}

func (g *GitHub) matchingNamedWatchSource(ctx context.Context, target CITarget, gate string) (bool, error) {
	repo, err := g.Repository(ctx, target.RepositoryID)
	if err != nil {
		return false, err
	}
	if repo.ID != target.RepositoryID || !strings.EqualFold(repo.FullName, target.Repository) || repo.DefaultBranch != gate {
		return false, nil
	}
	pull, err := g.Pull(ctx, repo.FullName, target.PullNumber)
	if err != nil {
		return false, err
	}
	return pull.State == "open" && !pull.Merged && pull.RepositoryID == target.RepositoryID && pull.Number == target.PullNumber &&
		pull.HeadSHA == target.HeadSHA && pull.BaseSHA == target.BaseSHA && pull.BaseRef == target.BaseRef, nil
}

// QualifyNamedWatchRegistration derives run, merge, check, and job identity
// from the actual provider. The account is selected by the server, not input.
func (g *GitHub) QualifyNamedWatchRegistration(ctx context.Context, target CITarget, selector CIMainJobSelector, account int64) (cimodel.NamedWatchIdentity, NamedWaitRegistration, error) {
	var zero cimodel.NamedWatchIdentity
	var denied NamedWaitRegistration
	if g == nil || ctx == nil || !selector.Valid() || account < 1 || !lowerCISHA(target.HeadSHA) || !lowerCISHA(target.BaseSHA) ||
		target.RepositoryID < 1 || !validRepositorySelector(target.Repository) || !validPullNumber(target.PullNumber) {
		return zero, denied, invalidSelector()
	}
	ctx, cancel := context.WithTimeout(ctx, CIObservationTimeout)
	defer cancel()
	ok, err := g.namedWaitReaderMatches(ctx, account)
	if err != nil || !ok {
		return zero, denied, err
	}
	repo, err := g.Repository(ctx, target.RepositoryID)
	if err != nil {
		return zero, denied, err
	}
	if repo.ID != target.RepositoryID || !strings.EqualFold(repo.FullName, target.Repository) || !validRequiredBranch(repo.DefaultBranch) {
		return zero, denied, nil
	}
	pull, err := g.Pull(ctx, repo.FullName, target.PullNumber)
	if err != nil {
		return zero, denied, err
	}
	if pull.State != "open" || pull.Merged || pull.RepositoryID != repo.ID || pull.Number != target.PullNumber ||
		pull.HeadSHA != target.HeadSHA || pull.BaseSHA != target.BaseSHA || !validRequiredBranch(pull.BaseRef) {
		return zero, denied, nil
	}
	target.BaseRef = pull.BaseRef
	authority, err := g.RequiredCheckAuthority(ctx, target.Repository, repo.DefaultBranch)
	if err != nil {
		return zero, denied, err
	}
	first, err := g.observeCIWithInitialAuthority(ctx, target, repo.DefaultBranch, &authority, time.Time{})
	if err != nil {
		return zero, denied, err
	}
	if first.Candidate == nil || first.Candidate.MergeState != "verified" || first.Actions == nil || first.Results == nil ||
		first.State != first.Assessment.State || first.Reason != first.Assessment.Reason ||
		(first.State != "pending" && first.State != "failed" && first.State != "satisfied") {
		return zero, denied, nil
	}
	if first, err = g.headKeyedNamedWaitEvidence(ctx, first); err != nil {
		return zero, denied, err
	}
	runs, err := latestNamedWaitRuns(*first.Actions, target)
	if err != nil {
		return zero, denied, err
	}
	for _, run := range runs.Runs {
		if run.WorkflowID != selector.WorkflowID || run.Event != "pull_request" || run.Status != "in_progress" || !run.attributesNamedPull(target) {
			continue
		}
		var attempt ActionsAttempt
		for _, a := range first.Attempts {
			if matchingCIWorkflowAttempt(run, a) {
				attempt = a
				break
			}
		}
		if !matchingCIWorkflowAttempt(run, attempt) {
			attempt, err = g.currentActionsAttempt(ctx, first.Actions.Repository, first.Actions.HeadSHA, run.CheckSuiteID, &run)
			if err != nil {
				return zero, denied, err
			}
			first.Attempts = append(first.Attempts, attempt)
		}
		job := projectCIMainJob(run, attempt, selector)
		if job.Status != "running" {
			return zero, denied, nil
		}
		var checkID int64
		for _, j := range attempt.Jobs {
			if j.ID == job.JobID {
				checkID = j.CheckRunID
			}
		}
		for _, check := range first.Results.Checks {
			if check.ID != checkID {
				continue
			}
			p := namedWaitRequest{target: target, gate: repo.DefaultBranch, merge: first.Candidate.MergeSHA, selector: selector,
				run: run.ID, attempt: run.RunAttempt, checkName: check.Name, checkApp: check.AppID, readerAccount: account}
			second, err := g.namedWaitSnapshot(ctx, p)
			if err != nil {
				return zero, denied, err
			}
			ok, err := g.matchingNamedWatchSource(ctx, target, p.gate)
			if err != nil || !ok {
				return zero, denied, err
			}
			ok, err = g.namedWaitReaderMatches(ctx, account)
			if err != nil || !ok {
				return zero, denied, err
			}
			proof, ok := qualifyActiveNamedWait(first, second, p)
			if !ok {
				return zero, denied, nil
			}
			if ctx.Err() != nil {
				return zero, denied, providerError("provider_unavailable", "The provider request was canceled.", 0, 0, false)
			}
			completedAt := time.Now()
			exact := namedWatchExact(proof.request, proof.identity)
			return exact, NamedWaitRegistration{&namedWaitRegistrationWitness{exact: exact, at: completedAt}}, nil
		}
	}
	return zero, denied, nil
}

func namedWatchExact(r namedWaitRequest, id namedWaitIdentity) cimodel.NamedWatchIdentity {
	return cimodel.NamedWatchIdentity{Repository: r.target.Repository, RepositoryID: r.target.RepositoryID, PullNumber: r.target.PullNumber,
		HeadSHA: r.target.HeadSHA, BaseSHA: r.target.BaseSHA, BaseRef: r.target.BaseRef, MergeSHA: r.merge, GateRef: r.gate,
		WorkflowID: r.selector.WorkflowID, JobName: r.selector.Name, RunID: r.run, Attempt: r.attempt, JobID: id.job,
		CheckName: r.checkName, CheckRunID: id.check, CheckSuiteID: id.suite, CheckAppID: r.checkApp, AccountID: r.readerAccount}
}

// QualifyNamedWatchSuccess returns sealed completion for a retained exact ID.
// Do not call this without the original opted-in static row and its binding.
func (g *GitHub) QualifyNamedWatchSuccess(ctx context.Context, id cimodel.NamedWatchIdentity, account int64) (NamedWaitSuccess, bool, error) {
	if g == nil || ctx == nil || !id.Valid() || account != id.AccountID {
		return NamedWaitSuccess{}, false, invalidSelector()
	}
	ctx, cancel := context.WithTimeout(ctx, CIObservationTimeout)
	defer cancel()
	target := CITarget{RepositoryID: id.RepositoryID, Repository: id.Repository, PullNumber: id.PullNumber, HeadSHA: id.HeadSHA, BaseSHA: id.BaseSHA, BaseRef: id.BaseRef}
	ok, err := g.matchingNamedWatchSource(ctx, target, id.GateRef)
	if err != nil || !ok {
		return NamedWaitSuccess{}, false, err
	}
	proof, ok, err := g.observeSuccessfulNamedWait(ctx, namedWaitRequest{target: target, gate: id.GateRef, merge: id.MergeSHA,
		selector: CIMainJobSelector{WorkflowID: id.WorkflowID, Name: id.JobName}, run: id.RunID, attempt: id.Attempt,
		checkName: id.CheckName, checkApp: id.CheckAppID, readerAccount: account}, namedWaitIdentity{job: id.JobID, check: id.CheckRunID, suite: id.CheckSuiteID})
	if err != nil || !ok {
		return NamedWaitSuccess{}, false, err
	}
	ok, err = g.matchingNamedWatchSource(ctx, target, id.GateRef)
	if err != nil || !ok {
		return NamedWaitSuccess{}, false, err
	}
	if ctx.Err() != nil {
		return NamedWaitSuccess{}, false, providerError("provider_unavailable", "The provider request was canceled.", 0, 0, false)
	}
	// The witness has not left this function. Start its local handoff only
	// after the final source recheck, without refreshing gate ObservedAt.
	proof.witness.observedAt = time.Now()
	return proof, true, nil
}
