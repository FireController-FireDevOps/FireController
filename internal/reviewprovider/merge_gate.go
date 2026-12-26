package reviewprovider

import (
	"context"
	"slices"
	"strings"
	"time"
)

// ObserveMergeGateCI reads the explicitly configured native checks for an exact
// top PR. Passing requires a verified test merge and uses the ordinary native
// result selection for that exact comparison. The gate marker is filtered from
// every result inventory. With previousBase, GitHub's attributable test merge on
// an earlier base stands in for the current one (see PreviousBaseMerge).
func (g *GitHub) ObserveMergeGateCI(ctx context.Context, target CITarget, gateRef string, required []RequiredCheck, gateContext string, previousBase bool) (out CIObservation, err error) {
	if ctx == nil || !validRepositorySelector(target.Repository) || target.RepositoryID <= 0 || !validPullNumber(target.PullNumber) ||
		!lowerCISHA(target.HeadSHA) || !lowerCISHA(target.BaseSHA) || !validRequiredBranch(target.BaseRef) ||
		!validRequiredBranch(gateRef) || !validRequiredContext(gateContext) || !validMergeGateChecks(required, gateContext) {
		return CIObservation{}, invalidSelector()
	}
	now := time.Now().UTC()
	out = CIObservation{
		Target: target, State: "unproven", Reason: "ci_target_unproven", StartedAt: now,
		Authority: RequiredCheckAuthority{
			State: "complete", Repository: target.Repository, Branch: gateRef,
			ObservedAt: now, Strict: true, Checks: slices.Clone(required),
		},
	}
	sortRequiredChecks(out.Authority.Checks)
	stage := "candidate"
	ctx, cancel := context.WithTimeout(ctx, CIObservationTimeout)
	defer cancel()
	defer func() {
		out.ObservedAt = time.Now().UTC()
		recordMergeGateCIRead(ctx, target, stage, err, out.ObservedAt)
		if err != nil {
			err = &ciCollectionError{stage: stage, cause: err}
		}
	}()

	commits := make(map[string]githubCIMerge, 2)
	candidate, err := g.pullCICandidate(ctx, target.Repository, target.RepositoryID, target.PullNumber, target.HeadSHA, commits)
	if err == nil && ctx.Err() != nil {
		err = providerTransportError(ctx, nil, false)
	}
	if err == nil && previousBase {
		candidate = PreviousBaseMerge(candidate)
	}
	out.Candidate, out.MergeState = &candidate, candidate.MergeState
	if err != nil {
		out.Reason = "ci_source_unavailable"
		return out, err
	}
	// The gate pins the verified live merge parent, which can differ from the
	// cached base SHA on the PR. Keep the other PR identity checks.
	metadataTarget := target
	metadataTarget.BaseSHA = candidate.BaseSHA
	if !matchesCITarget(candidate, metadataTarget) || candidate.MergeState != "verified" || candidate.MergeBaseParentSHA != target.BaseSHA {
		if candidate.Reason != "" {
			out.Reason = candidate.Reason
		}
		return out, nil
	}

	read := func(ctx context.Context, repository, sha string) (CIResultInventory, error) {
		inventory, err := g.CIResults(ctx, repository, sha)
		if err != nil {
			return CIResultInventory{}, err
		}
		inventory.Checks = slices.DeleteFunc(inventory.Checks, func(check CICheckRun) bool {
			return strings.EqualFold(check.Name, gateContext)
		})
		inventory.Statuses = slices.DeleteFunc(inventory.Statuses, func(status CICommitStatus) bool {
			return strings.EqualFold(status.Context, gateContext)
		})
		return inventory, nil
	}

	if err = g.collectCIBodyWithGateContext(ctx, candidate, &out, &stage, read, gateContext); err != nil || out.State != "satisfied" {
		return out, err
	}

	// The first passing assessment is provisional until the exact source and
	// relevant check and run inventories have been read again.
	out.State, out.Reason = "unproven", "ci_observation_changed"
	stage = "candidate_recheck"
	final, err := g.pullCICandidate(ctx, target.Repository, target.RepositoryID, target.PullNumber, target.HeadSHA, commits)
	if err == nil && ctx.Err() != nil {
		err = providerTransportError(ctx, nil, false)
	}
	if err == nil && previousBase {
		final = PreviousBaseMerge(final)
	}
	if err != nil || !sameCICandidate(candidate, final) {
		return out, err
	}
	err = g.finishCIResultsWithReader(ctx, candidate, &out, &stage, read)
	return out, err
}

// A nil-error capacity or incomplete result can be returned after cancellation.
// Retain the old streak in that case, but record a classified provider failure.
func recordMergeGateCIRead(ctx context.Context, target CITarget, stage string, err error, at time.Time) {
	if err != nil || ctx.Err() == nil {
		recordCIRead(target, stage, err, at)
	}
}

// PreviousBaseMerge treats an attributable test merge on an earlier base as
// verified. The provider only reports that mismatch when GitHub says the PR is
// mergeable, the head is a parent of the merge and the PR stayed unchanged
// across the reads. The mismatch record stays on the result. Any other
// candidate is returned unchanged.
func PreviousBaseMerge(c CICandidate) CICandidate {
	m := c.MergeBaseMismatch
	if c.State != "unproven" || c.Reason != "ci_merge_base_mismatch" || m == nil || c.MergeSHA != "" ||
		!lowerCISHA(m.MergeSHA) || !lowerCISHA(m.MergeBaseParentSHA) {
		return c
	}
	c.State, c.Reason, c.MergeState = "complete", "", "verified"
	c.MergeSHA, c.MergeBaseParentSHA = m.MergeSHA, m.MergeBaseParentSHA
	return c
}

func validMergeGateChecks(checks []RequiredCheck, gateContext string) bool {
	if len(checks) == 0 || len(checks) > 128 {
		return false
	}
	seen := make(map[string]bool, len(checks))
	for _, check := range checks {
		if !validRequiredContext(check.Context) || check.AppID < 0 || strings.EqualFold(check.Context, gateContext) || seen[check.Context] {
			return false
		}
		seen[check.Context] = true
	}
	return true
}
