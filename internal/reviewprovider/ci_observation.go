package reviewprovider

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"
)

// CIObservationTimeout bounds a complete gate read, including its final rechecks.
const CIObservationTimeout = 40 * time.Second

// CITarget is an explicit observed source assertion, not a discovery selector.
type CITarget struct {
	RepositoryID int64  `json:"repository_id"`
	PullNumber   int64  `json:"pull_number"`
	Repository   string `json:"repository"`
	HeadSHA      string `json:"head_sha"`
	BaseSHA      string `json:"base_sha"`
	BaseRef      string `json:"base_ref"`
}

// CIObservation retains collected facts, including an empty test-merge
// inventory when it justifies head fallback. Nil pointers mean not fetched.
// Even a satisfied observation is not merge readiness or an atomic provider
// snapshot; its final reads bound detectable movement during collection.
type CIObservation struct {
	Assessment        RequiredCIAssessment   `json:"assessment"`
	Target            CITarget               `json:"target"`
	SelectedCommitSHA string                 `json:"selected_commit_sha"`
	Selection         string                 `json:"selection"`
	MergeState        string                 `json:"merge_state"`
	State             string                 `json:"state"`
	Reason            string                 `json:"reason"`
	StartedAt         time.Time              `json:"started_at"`
	ObservedAt        time.Time              `json:"observed_at"`
	Authority         RequiredCheckAuthority `json:"authority"`
	Candidate         *CICandidate           `json:"candidate,omitempty"`
	Results           *CIResultInventory     `json:"results,omitempty"`
	Actions           *ActionsHeadInventory  `json:"actions,omitempty"`
	Attempts          []ActionsAttempt       `json:"attempts"`
	TestMergeResults  *CIResultInventory     `json:"test_merge_results,omitempty"`
	// Optional attention proof is ephemeral and never joins required CI credit.
	WorkflowAttempts    []ActionsAttempt       `json:"-"`
	WorkflowActions     *ActionsHeadInventory  `json:"-"`
	WorkflowHeadActions *ActionsHeadInventory  `json:"-"`
	MainJobs            []CIMainJobObservation `json:"-"`
}

// ObserveRequiredCI performs bounded read-only collection for one exact target.
// Required context/app identity determines workflow fanout. Result-count movement
// permits one same-commit recollection within CIResults' original budgets. No
// job carry-forward, optional workflow walk or external mutation is performed.
func (g *GitHub) ObserveRequiredCI(ctx context.Context, target CITarget) (CIObservation, error) {
	return g.observeCI(ctx, target, target.BaseRef)
}

// ObserveCIGate assesses an explicitly selected branch's required checks against
// this PR's actual source candidate. The caller selects the gate; it never
// substitutes for the target's base branch, commit or test-merge verification.
func (g *GitHub) ObserveCIGate(ctx context.Context, target CITarget, gateRef string) (CIObservation, error) {
	return g.observeCI(ctx, target, gateRef)
}

func (g *GitHub) observeCI(ctx context.Context, target CITarget, gateRef string) (CIObservation, error) {
	return g.observeCIWithInitialAuthority(ctx, target, gateRef, nil, time.Time{})
}

func (g *GitHub) observeCIWithInitialAuthority(ctx context.Context, target CITarget, gateRef string, initial *RequiredCheckAuthority, started time.Time) (CIObservation, error) {
	return g.observeCIWithAuthorityReuse(ctx, target, gateRef, initial, started, false)
}

// An explicit earlier cohort authority must carry its own reuse flag. Named
// watches supply a fresh initial read and retain their independent brackets.
func (g *GitHub) observeCIWithAuthorityReuse(ctx context.Context, target CITarget, gateRef string, initial *RequiredCheckAuthority, started time.Time, reusedAuthority bool) (out CIObservation, err error) {
	if ctx == nil || !validRepositorySelector(target.Repository) || target.RepositoryID <= 0 || !validPullNumber(target.PullNumber) || !lowerCISHA(target.HeadSHA) || !lowerCISHA(target.BaseSHA) || !validRequiredBranch(target.BaseRef) || !validRequiredBranch(gateRef) {
		return CIObservation{}, invalidSelector()
	}
	out = CIObservation{Target: target, State: "unproven", Reason: "ci_authority_unproven", StartedAt: time.Now().UTC()}
	if !started.IsZero() {
		out.StartedAt = started
	}
	stage := "authority"
	ctx, cancel := context.WithTimeout(ctx, CIObservationTimeout)
	defer cancel()
	defer func() {
		out.ObservedAt = time.Now().UTC()
		// The observation may return an explanatory nil-error result after
		// cancellation. Only a completed read clears a fault streak. Check
		// before our own deferred cancel; preserve classified provider faults.
		if err != nil || ctx.Err() == nil {
			recordCIRead(target, stage, err, out.ObservedAt)
		}
		if err != nil {
			err = &ciCollectionError{stage: stage, cause: err}
		}
	}()
	if initial == nil {
		out.Authority, err, reusedAuthority = g.initialRequiredCheckAuthorityWithReuse(ctx, target.Repository, gateRef)
	} else {
		out.Authority = *initial
		out.Authority.Checks = slices.Clone(initial.Checks)
	}
	if err != nil || out.Authority.State != "complete" || out.Authority.Checks == nil {
		return out, err
	}
	if len(out.Authority.Checks) > 128 {
		out.Reason = "ci_required_context_capacity"
		return out, nil
	}
	// Ordinary observations retain independent, fresh immutable and mutable
	// witnesses. Only the explicit optimized gate/cohort paths reuse commits.
	stage = "candidate"
	candidate, err := g.pullCICandidate(ctx, target.Repository, target.RepositoryID, target.PullNumber, target.HeadSHA, nil)
	if err == nil {
		candidate, err = g.provenPreviousBase(ctx, candidate)
	}
	out.Candidate, out.MergeState = &candidate, candidate.MergeState
	if err != nil {
		out.Reason = "ci_source_unavailable"
		return out, err
	}
	if !matchesCITarget(candidate, target) && !NonstrictHeadCICandidate(candidate, target, out.Authority) {
		out.Reason = "ci_target_unproven"
		// Keep a known candidate diagnostic visible in the compact result. A
		// mergeable PR can still expose a stale, unverified test merge.
		if candidate.State == "unproven" {
			switch candidate.Reason {
			case "ci_merge_identity_unproven", "ci_merge_base_mismatch", "ci_merge_pending", "ci_candidate_changed", "ci_target_changed":
				out.Reason = candidate.Reason
			}
		}
		return out, nil
	}
	if err = g.collectCIBody(ctx, candidate, &out, &stage); err != nil {
		return out, err
	}
	if reusedAuthority && out.State == "failed" {
		err = g.recheckFailedAuthority(ctx, gateRef, &out, &stage)
		return out, err
	}
	err = g.finishCIProof(ctx, gateRef, candidate, nil, &out, &stage)
	return out, err
}

// A cached or earlier shared requirement could have been removed since it
// was read. Retain the provisional assessment but do not emit a terminal
// failure until the branch's independent authority read still matches.
func (g *GitHub) recheckFailedAuthority(ctx context.Context, gateRef string, out *CIObservation, stage *string) error {
	failedReason := out.Reason
	out.State, out.Reason = "unproven", "ci_observation_changed"
	*stage = "authority_recheck"
	authority, err := g.RequiredCheckAuthority(ctx, out.Target.Repository, gateRef)
	if err != nil || !sameCIAuthority(out.Authority, authority) {
		return err
	}
	if ctx.Err() != nil {
		return providerTransportError(ctx, nil, false)
	}
	out.State, out.Reason = "failed", failedReason
	return nil
}

// NonstrictHeadCICandidate permits only head CI under complete non-strict
// authority when a stable cached PR comparison trails the live base. It does
// not verify or select that stale test merge, or establish merge readiness.
func NonstrictHeadCICandidate(candidate CICandidate, target CITarget, authority RequiredCheckAuthority) bool {
	if authority.State != "complete" || authority.Reason != "" || authority.Strict || authority.Checks == nil || authority.ObservedAt.IsZero() || !strings.EqualFold(authority.Repository, target.Repository) || !validRequiredBranch(authority.Branch) ||
		candidate.State != "unproven" || candidate.Reason != "ci_merge_base_mismatch" || candidate.MergeState != "unproven" || candidate.MergeSHA != "" || candidate.MergeBaseParentSHA != "" || candidate.ObservedAt.IsZero() ||
		candidate.RepositoryID != target.RepositoryID || !strings.EqualFold(candidate.Repository, target.Repository) || candidate.PullNumber != target.PullNumber || candidate.HeadSHA != target.HeadSHA || candidate.BaseSHA != target.BaseSHA || candidate.BaseRef != target.BaseRef ||
		!validRepositorySelector(target.Repository) || target.RepositoryID <= 0 || !validPullNumber(target.PullNumber) || !lowerCISHA(target.HeadSHA) || !lowerCISHA(target.BaseSHA) || !validRequiredBranch(target.BaseRef) {
		return false
	}
	m := candidate.MergeBaseMismatch
	return m != nil && lowerCISHA(m.PRBaseSHA) && lowerCISHA(m.LiveBaseSHA) && lowerCISHA(m.MergeSHA) && lowerCISHA(m.MergeBaseParentSHA) &&
		m.PRBaseSHA == candidate.BaseSHA && m.MergeBaseParentSHA == m.PRBaseSHA && m.LiveBaseSHA != m.MergeBaseParentSHA && m.MergeBaseParentSHA != candidate.HeadSHA && m.MergeSHA != candidate.HeadSHA && m.MergeSHA != m.MergeBaseParentSHA
}

func matchesCITarget(candidate CICandidate, target CITarget) bool {
	return candidate.State == "complete" && candidate.RepositoryID == target.RepositoryID && strings.EqualFold(candidate.Repository, target.Repository) && candidate.PullNumber == target.PullNumber && candidate.HeadSHA == target.HeadSHA && candidate.BaseSHA == target.BaseSHA && candidate.BaseRef == target.BaseRef
}

func relevantCIWorkflows(required []RequiredCheck, results CIResultInventory, actions ActionsHeadInventory) map[int64]bool {
	suites := make(map[int64]int64, len(actions.Runs))
	for _, run := range actions.Runs {
		suites[run.CheckSuiteID] = run.WorkflowID
	}
	relevant := map[int64]bool{}
	for _, check := range results.Checks {
		for _, need := range required {
			name := check.Name
			if check.IdentityName != "" {
				name = check.IdentityName
			}
			if name == need.Context && (need.AppID == 0 || check.AppID == need.AppID) && suites[check.SuiteID] > 0 {
				relevant[suites[check.SuiteID]] = true
			}
		}
	}
	return relevant
}

func sameCIAuthority(a, b RequiredCheckAuthority) bool {
	a.ObservedAt, b.ObservedAt = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}
func sameCICandidate(a, b CICandidate) bool {
	a.ObservedAt, b.ObservedAt = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}
func sameCIResults(a, b CIResultInventory) bool {
	a.ObservedAt, b.ObservedAt = time.Time{}, time.Time{}
	a.Checks, b.Checks = slices.Clone(a.Checks), slices.Clone(b.Checks)
	slices.SortFunc(a.Checks, func(a, b CICheckRun) int { return compareCIID(a.ID, b.ID) })
	slices.SortFunc(b.Checks, func(a, b CICheckRun) int { return compareCIID(a.ID, b.ID) })
	return reflect.DeepEqual(a, b)
}
func sameCIActions(a, b ActionsHeadInventory) bool {
	a.ObservedAt, b.ObservedAt = time.Time{}, time.Time{}
	a.Runs, b.Runs = slices.Clone(a.Runs), slices.Clone(b.Runs)
	// Branch attribution is only used by watched-branch health; named-pull attribution is only used by the named watch.
	for i := range a.Runs {
		a.Runs[i].HeadBranch = ""
		a.Runs[i].namedPull = namedRunPull{}
		a.Runs[i].mainJobPull = 0
	}
	for i := range b.Runs {
		b.Runs[i].HeadBranch = ""
		b.Runs[i].namedPull = namedRunPull{}
		b.Runs[i].mainJobPull = 0
	}
	slices.SortFunc(a.Runs, func(a, b ActionsHeadRun) int { return compareCIID(a.ID, b.ID) })
	slices.SortFunc(b.Runs, func(a, b ActionsHeadRun) int { return compareCIID(a.ID, b.ID) })
	return reflect.DeepEqual(a, b)
}
func compareCIID(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
