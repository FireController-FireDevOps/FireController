package reviewprovider

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ScopedStackCIContext      = "stack-validate"
	scopedStackCIRepository   = "FireController-FireDevOps/FireController"
	scopedStackCIRepositoryID = 1418705294
	scopedStackCIWorkflowID   = 384212344
	scopedStackCIAppID        = 15368
	scopedStackCIMarkerPrefix = "Stack comparison v1 "
)

// ScopedStackCI is a watch-only verdict for the exact FireController stack
// comparison. Its check is attached to the head; its marker proves the merge.
// Others are the default branch's remaining required checks as the ordinary
// observation assessed them; the merge gate is left out because it only
// judges PRs into the default branch.
type ScopedStackCI struct {
	Check             CICheckRun
	RunID, RunAttempt int64
	MergeSHA          string
	ObservedAt        time.Time
	Others            []RequiredCIAssessmentCheck
}

var scopedStackValidate = RequiredCheck{Context: "validate", AppID: scopedStackCIAppID}

// ScopedStackCIEligible bounds the repository and target branch of the watch
// alternative. The observer additionally verifies the full source identity.
func ScopedStackCIEligible(repositoryID int64, baseRef string) bool {
	return repositoryID == scopedStackCIRepositoryID && baseRef != "main" && baseRef != "develop" && validRequiredBranch(baseRef)
}

// ObserveScopedStackCI can establish a scoped stack verdict without changing
// the actual branch authority or the ordinary gate observation.
func (g *GitHub) ObserveScopedStackCI(ctx context.Context, original CIObservation) (*ScopedStackCI, error) {
	target, authority, candidate := original.Target, original.Authority, original.Candidate
	actions, results, mergeResults := original.Actions, original.Results, original.TestMergeResults
	if ctx == nil || !ScopedStackCIEligible(target.RepositoryID, target.BaseRef) || !strings.EqualFold(target.Repository, scopedStackCIRepository) ||
		!validPullNumber(target.PullNumber) || !lowerCISHA(target.HeadSHA) || !lowerCISHA(target.BaseSHA) ||
		authority.State != "complete" || authority.Reason != "" || authority.ObservedAt.IsZero() || authority.Branch != "main" ||
		!strings.EqualFold(authority.Repository, target.Repository) || !slices.Contains(authority.Checks, scopedStackValidate) ||
		candidate == nil || candidate.Reason != "" || candidate.ObservedAt.IsZero() || candidate.MergeBaseMismatch != nil ||
		!matchesCITarget(*candidate, target) || original.MergeState != "verified" || candidate.MergeState != "verified" ||
		!lowerCISHA(candidate.MergeSHA) || candidate.MergeSHA == target.HeadSHA || candidate.MergeSHA == target.BaseSHA || candidate.MergeBaseParentSHA != target.BaseSHA ||
		original.Selection != "head" || original.SelectedCommitSHA != target.HeadSHA || !scopedStackDefaultCheckMissing(original) ||
		mergeResults == nil || mergeResults.ObservedAt.IsZero() || !strings.EqualFold(mergeResults.Repository, target.Repository) || mergeResults.HeadSHA != candidate.MergeSHA ||
		len(mergeResults.Checks) != 0 || slices.ContainsFunc(mergeResults.Statuses, notMergeGateStatus) ||
		actions == nil || actions.RepositoryID != target.RepositoryID || !strings.EqualFold(actions.Repository, target.Repository) || actions.HeadSHA != target.HeadSHA ||
		results == nil || results.ObservedAt.IsZero() || !strings.EqualFold(results.Repository, target.Repository) || results.HeadSHA != target.HeadSHA {
		return nil, nil
	}
	latest, err := LatestActionsRuns(*actions)
	if err != nil {
		return nil, err
	}
	var run ActionsHeadRun
	for _, row := range latest.Runs {
		if row.WorkflowID == scopedStackCIWorkflowID {
			run = row
			break
		}
	}
	if run.Event != "pull_request" || !scopedStackTerminal(run.Status, run.Conclusion) ||
		actions.comparisonWorkflowHeld(run.WorkflowID) {
		return nil, nil
	}
	if !slices.ContainsFunc(results.Checks, func(check CICheckRun) bool {
		return scopedStackCICheckMatches(check, run.CheckSuiteID, target.HeadSHA)
	}) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, CIObservationTimeout)
	defer cancel()
	attempt, err := g.CurrentActionsAttempt(ctx, target.Repository, target.HeadSHA, run.CheckSuiteID)
	if err != nil {
		return nil, err
	}
	if attempt.State != "complete" || attempt.RepositoryID != target.RepositoryID || attempt.RunID != run.ID || attempt.RunAttempt != run.RunAttempt ||
		attempt.RunNumber != run.RunNumber || attempt.WorkflowID != run.WorkflowID || attempt.Event != run.Event ||
		attempt.Status != run.Status || attempt.Conclusion != run.Conclusion {
		return nil, nil
	}
	marker := scopedStackCIMarkerPrefix + strconv.FormatInt(target.PullNumber, 10) + " " + candidate.MergeSHA + " " + target.BaseRef
	check, valid := scopedStackCIJobCheck(*results, attempt, marker)
	if !valid {
		return nil, nil
	}

	currentAuthority, err := g.RequiredCheckAuthority(ctx, target.Repository, authority.Branch)
	if err != nil || !sameCIAuthority(authority, currentAuthority) {
		return nil, err
	}
	currentCandidate, err := g.PullCICandidate(ctx, target.Repository, target.RepositoryID, target.PullNumber, target.HeadSHA)
	if err != nil || !sameCICandidate(*candidate, currentCandidate) {
		return nil, err
	}
	currentResults, err := g.CIResults(ctx, target.Repository, target.HeadSHA)
	if err != nil || !sameCIResults(*results, actions.comparisonResults(currentResults)) {
		return nil, err
	}
	currentActions, err := g.ActionsRunsForComparison(ctx, target, target.HeadSHA)
	if err != nil || !sameCIActions(*actions, currentActions) {
		return nil, err
	}
	// Head fallback was justified by the independently observed test merge
	// having no CI results (other than the merge gate's own status). Recheck
	// that same evidence before replacing the missing default validate check.
	currentMergeResults, err := g.CIResults(ctx, target.Repository, candidate.MergeSHA)
	if err != nil || !sameCIResults(*mergeResults, currentMergeResults) {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var others []RequiredCIAssessmentCheck
	for _, entry := range original.Assessment.Checks {
		if (RequiredCheck{Context: entry.Context, AppID: entry.AppID}) != scopedStackValidate && !strings.EqualFold(entry.Context, MergeGateContext) {
			others = append(others, entry)
		}
	}
	return &ScopedStackCI{Check: check, RunID: run.ID, RunAttempt: run.RunAttempt, MergeSHA: candidate.MergeSHA, ObservedAt: time.Now().UTC(), Others: others}, nil
}

// The ordinary observation must cover exactly the authority's checks, with
// validate itself missing: stack PRs run stack-validate in its place.
func scopedStackDefaultCheckMissing(o CIObservation) bool {
	if o.State != "unproven" || o.Reason != "ci_required_checks_unproven" || o.Assessment.State != "unproven" || len(o.Assessment.Checks) != len(o.Authority.Checks) {
		return false
	}
	seen := make(map[RequiredCheck]bool, len(o.Assessment.Checks))
	for _, entry := range o.Assessment.Checks {
		key := RequiredCheck{Context: entry.Context, AppID: entry.AppID}
		if seen[key] || !slices.Contains(o.Authority.Checks, key) {
			return false
		}
		seen[key] = true
	}
	i := slices.IndexFunc(o.Assessment.Checks, func(entry RequiredCIAssessmentCheck) bool {
		return entry.Context == scopedStackValidate.Context && entry.AppID == scopedStackValidate.AppID
	})
	if i < 0 {
		return false
	}
	entry := o.Assessment.Checks[i]
	return entry.State == "unproven" && entry.StatusID == 0 &&
		(entry.Reason == "ci_required_check_missing" || entry.Reason == "ci_current_check_missing")
}

func scopedStackTerminal(status, conclusion string) bool {
	return status == "completed" && (conclusion == "success" || conclusion == "failure")
}

func scopedStackCIJobCheck(results CIResultInventory, attempt ActionsAttempt, marker string) (CICheckRun, bool) {
	var selected ActionsJob
	for _, job := range attempt.Jobs {
		if job.Name == ScopedStackCIContext {
			if selected.ID != 0 {
				return CICheckRun{}, false
			}
			selected = job
		}
	}
	if selected.ID == 0 || selected.StackComparison != marker || !scopedStackTerminal(selected.Status, selected.Conclusion) {
		return CICheckRun{}, false
	}
	for _, check := range results.Checks {
		if check.ID == selected.CheckRunID && scopedStackCICheckMatches(check, attempt.CheckSuiteID, attempt.HeadSHA) && check.Conclusion == selected.Conclusion {
			return check, true
		}
	}
	return CICheckRun{}, false
}

func scopedStackCICheckMatches(check CICheckRun, suiteID int64, head string) bool {
	return !check.NameDisplayOnly && check.Name == ScopedStackCIContext && check.AppID == scopedStackCIAppID && check.SuiteID == suiteID && check.HeadSHA == head &&
		scopedStackTerminal(check.Status, check.Conclusion)
}

func scopedStackCIMarker(raw json.RawMessage) string {
	var steps []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}
	if decodeProviderJSON(raw, &steps) != nil {
		return ""
	}
	var marker string
	for _, step := range steps {
		if !strings.HasPrefix(step.Name, "Stack comparison") {
			continue
		}
		comparison, found := strings.CutPrefix(step.Name, scopedStackCIMarkerPrefix)
		parts := strings.Split(comparison, " ")
		if marker != "" || !found || len(parts) != 3 || step.Status != "completed" || step.Conclusion != "success" {
			return ""
		}
		number, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || !validPullNumber(number) || strconv.FormatInt(number, 10) != parts[0] || !lowerCISHA(parts[1]) || !validRequiredBranch(parts[2]) {
			return ""
		}
		marker = step.Name
	}
	return marker
}
