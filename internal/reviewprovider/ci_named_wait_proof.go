package reviewprovider

import (
	"strings"
	"time"
)

type namedWaitRequest struct {
	target       CITarget
	gate, merge  string
	selector     CIMainJobSelector
	run, attempt int64
	checkName    string
	checkApp     int64
	// Set only by the future server-side, independently configured reader binding.
	// It is not a GitHub workflow actor, repository owner, or caller-supplied ID.
	readerAccount int64
}

type namedWaitIdentity struct{ job, check, suite int64 }
type activeNamedWaitProof struct {
	request  namedWaitRequest
	identity namedWaitIdentity
	at       time.Time
}
type successfulNamedWaitProof struct {
	request  namedWaitRequest
	identity namedWaitIdentity
	at       time.Time
}
type namedWaitNative struct {
	identity          namedWaitIdentity
	run               ActionsHeadRun
	job               ActionsJob
	check             CICheckRun
	attemptObservedAt time.Time
}

// These classes are private. Only a future trusted provider collector may
// supply observations, separate from the native facts displayed by CI waits.
func namedWaitNativeFacts(o CIObservation, p namedWaitRequest) (namedWaitNative, bool) {
	var z namedWaitNative
	if !p.selector.Valid() || !lowerCISHA(p.merge) || p.merge == p.target.HeadSHA || p.merge == p.target.BaseSHA ||
		p.run <= 0 || p.attempt <= 0 || p.checkApp <= 0 || p.readerAccount <= 0 || !validRequiredContext(p.checkName) || !validRequiredBranch(p.gate) ||
		o.Target != p.target || o.Candidate == nil || !matchesCITarget(*o.Candidate, p.target) || o.Candidate.MergeState != "verified" ||
		o.Candidate.MergeSHA != p.merge || o.Candidate.MergeBaseParentSHA != p.target.BaseSHA ||
		o.ObservedAt.IsZero() || o.Candidate.ObservedAt.IsZero() || o.Authority.ObservedAt.IsZero() ||
		o.Authority.State != "complete" || o.Authority.Reason != "" || len(o.Authority.Checks) == 0 || o.Authority.Branch != p.gate || !strings.EqualFold(o.Authority.Repository, p.target.Repository) ||
		o.Results == nil || o.Results.ObservedAt.IsZero() || !strings.EqualFold(o.Results.Repository, p.target.Repository) || o.Results.HeadSHA != p.target.HeadSHA ||
		o.Actions == nil || o.Actions.RepositoryID != p.target.RepositoryID || !strings.EqualFold(o.Actions.Repository, p.target.Repository) || o.Actions.HeadSHA != p.target.HeadSHA {
		return z, false
	}
	// Require the provider's explicit run association to this PR and its
	// exact head/base comparison. This linkage does not attest to the merge
	// commit actually tested; merge coverage stays with the ordinary CI gate.
	// Protected-gate authority and named-job evidence are separate. The
	// named check need not be protected itself and never contributes credit
	// to the ordinary gate; the provider must prove its exact native link.
	latest, err := latestNamedWaitRuns(*o.Actions, p.target)
	if err != nil {
		return z, false
	}
	for _, r := range latest.Runs {
		if r.WorkflowID == p.selector.WorkflowID {
			z.run = r
			break
		}
	}
	if z.run.ID != p.run || z.run.RunAttempt != p.attempt || z.run.Event != "pull_request" || !z.run.attributesNamedPull(p.target) ||
		o.Actions.comparisonWorkflowHeld(z.run.WorkflowID) {
		return z, false
	}
	var owned ActionsAttempt
	attempts := 0
	for _, a := range o.Attempts {
		if matchingCIWorkflowAttempt(z.run, a) {
			owned = a
			attempts++
		}
	}
	if attempts != 1 || !validCIWorkflowJobs(z.run, owned) {
		return z, false
	}
	jobs := 0
	for _, j := range owned.Jobs {
		if j.Name == p.selector.Name {
			// A matching display label is not exact job-name evidence.
			// Refuse it rather than discarding an ambiguous match.
			if j.NameDisplayOnly {
				return z, false
			}
			z.job = j
			jobs++
		}
	}
	if jobs != 1 {
		return z, false
	}
	checks := 0
	for _, c := range o.Results.Checks {
		if c.ID == z.job.CheckRunID {
			z.check = c
			checks++
		}
	}
	if checks != 1 || z.check.SuiteID != z.run.CheckSuiteID || z.check.AppID != p.checkApp ||
		z.check.NameDisplayOnly || z.check.Name != p.checkName || z.check.HeadSHA != p.target.HeadSHA || z.check.Status != z.job.Status ||
		z.check.Conclusion != z.job.Conclusion || !validCIStateFacts(z.check.Status, z.check.Conclusion, z.check.StartedAt, z.check.CompletedAt) {
		return z, false
	}
	z.attemptObservedAt = owned.ObservedAt
	z.identity = namedWaitIdentity{job: z.job.ID, check: z.check.ID, suite: z.run.CheckSuiteID}
	return z, true
}

func stableNamedWaitFacts(first, last CIObservation, p namedWaitRequest) (namedWaitNative, bool) {
	a, ok := namedWaitNativeFacts(first, p)
	if !ok {
		return namedWaitNative{}, false
	}
	b, ok := namedWaitNativeFacts(last, p)
	return b, ok && last.ObservedAt.After(first.ObservedAt) &&
		last.Authority.ObservedAt.After(first.Authority.ObservedAt) && last.Candidate.ObservedAt.After(first.Candidate.ObservedAt) &&
		last.Results.ObservedAt.After(first.Results.ObservedAt) && last.Actions.ObservedAt.After(first.Actions.ObservedAt) &&
		b.attemptObservedAt.After(a.attemptObservedAt) &&
		sameCICandidate(*first.Candidate, *last.Candidate) && sameCIAuthority(first.Authority, last.Authority) &&
		sameCIResults(*first.Results, *last.Results) && sameCIActions(*first.Actions, *last.Actions) &&
		a.identity == b.identity && a.job == b.job && a.check == b.check
}

func qualifyActiveNamedWait(first, last CIObservation, p namedWaitRequest) (activeNamedWaitProof, bool) {
	f, ok := stableNamedWaitFacts(first, last, p)
	if !ok || f.run.Status != "in_progress" || f.run.Conclusion != "" || f.job.Status != "in_progress" || f.job.Conclusion != "" {
		return activeNamedWaitProof{}, false
	}
	return activeNamedWaitProof{p, f.identity, last.ObservedAt}, true
}

func qualifySuccessfulNamedWait(first, last CIObservation, p namedWaitRequest, registered namedWaitIdentity) (successfulNamedWaitProof, bool) {
	f, ok := stableNamedWaitFacts(first, last, p)
	activeRun := f.run.Status == "in_progress" && f.run.Conclusion == ""
	// A sibling job may fail the workflow without invalidating this named job.
	finishedRun := f.run.Status == "completed" && (f.run.Conclusion == "success" || f.run.Conclusion == "failure")
	if !ok || registered != f.identity || (!activeRun && !finishedRun) || f.job.Status != "completed" || f.job.Conclusion != "success" {
		return successfulNamedWaitProof{}, false
	}
	return successfulNamedWaitProof{p, f.identity, last.ObservedAt}, true
}
