package reviewprovider

import (
	"reflect"
	"slices"
	"strings"
)

// comparisonUncertainty retains ordinary competing run identities whose
// comparison origin has not been independently established. This is a hold
// witness only: it cannot establish a comparison, discard evidence, or
// qualify a successful check.
type comparisonUncertainty struct {
	RepositoryID int64
	Repository   string
	HeadSHA      string
	WorkflowID   int64
	Runs         []comparisonUncertainRun
}

type comparisonUncertainRun struct {
	ID           int64
	RunNumber    int64
	RunAttempt   int64
	CheckSuiteID int64
}

type comparisonUncertainScope struct {
	repositoryID int64
	repository   string
	headSHA      string
	workflowID   int64
}

// collectComparisonUncertainty accepts the complete native run inventory when
// comparison provenance is unproven, never display-derived declarations. Every
// relevant native run identity
// is retained. Only workflows with competing distinct runs get a hold witness.
// An unrecognized identity is not an empty, successful observation.
func collectComparisonUncertainty(unproven []ActionsHeadRun) ([]comparisonUncertainty, bool) {
	var groups []comparisonUncertainty
	indices := make(map[comparisonUncertainScope]int)
	seen := make(map[int64]struct{})
	latestNumber := make(map[comparisonUncertainScope]int64)
	for _, run := range unproven {
		scope := comparisonUncertainScope{run.RepositoryID, strings.ToLower(run.Repository), run.HeadSHA, run.WorkflowID}
		latestNumber[scope] = max(latestNumber[scope], run.RunNumber)
	}
	for _, run := range unproven {
		if run.RepositoryID <= 0 || run.Repository == "" || !lowerCISHA(run.HeadSHA) ||
			run.WorkflowID <= 0 || run.ID <= 0 || run.RunNumber <= 0 || run.RunAttempt <= 0 || run.CheckSuiteID <= 0 {
			return nil, false
		}
		if _, duplicate := seen[run.ID]; duplicate {
			return nil, false
		}
		seen[run.ID] = struct{}{}
		scope := comparisonUncertainScope{run.RepositoryID, strings.ToLower(run.Repository), run.HeadSHA, run.WorkflowID}
		// A completed older cancellation cannot supply positive or failed
		// check evidence. Retain it in the native inventory, but do not let
		// it alone create a comparison-origin hold on a newer run.
		if run.Status == "completed" && run.Conclusion == "cancelled" && run.RunNumber < latestNumber[scope] {
			continue
		}
		index, found := indices[scope]
		if !found {
			index = len(groups)
			indices[scope] = index
			groups = append(groups, comparisonUncertainty{
				RepositoryID: run.RepositoryID, Repository: scope.repository,
				HeadSHA: run.HeadSHA, WorkflowID: run.WorkflowID,
			})
		}
		groups[index].Runs = append(groups[index].Runs, comparisonUncertainRun{
			ID: run.ID, RunNumber: run.RunNumber, RunAttempt: run.RunAttempt, CheckSuiteID: run.CheckSuiteID,
		})
	}
	var affected []comparisonUncertainty
	for _, group := range groups {
		if len(group.Runs) > 1 {
			slices.SortFunc(group.Runs, func(a, b comparisonUncertainRun) int { return compareCIID(a.ID, b.ID) })
			affected = append(affected, group)
		}
	}
	slices.SortFunc(affected, func(a, b comparisonUncertainty) int {
		if order := compareCIID(a.RepositoryID, b.RepositoryID); order != 0 {
			return order
		}
		if order := strings.Compare(a.Repository, b.Repository); order != 0 {
			return order
		}
		if order := strings.Compare(a.HeadSHA, b.HeadSHA); order != 0 {
			return order
		}
		return compareCIID(a.WorkflowID, b.WorkflowID)
	})
	return affected, true
}

// affectsWorkflow is meaningful only after a consumer has independently bound
// its required context or named/stack proof to the exact native workflow.
func (u comparisonUncertainty) affectsWorkflow(repositoryID int64, repository, headSHA string, workflowID int64) bool {
	return u.RepositoryID == repositoryID && strings.EqualFold(u.Repository, repository) &&
		u.HeadSHA == headSHA && u.WorkflowID == workflowID && len(u.Runs) > 1
}

func comparisonUncertaintyForInventory(in ActionsHeadInventory) ([]comparisonUncertainty, bool) {
	var pulls []ActionsHeadRun
	for _, run := range in.Runs {
		if run.Event == "pull_request" {
			pulls = append(pulls, run)
		}
	}
	return collectComparisonUncertainty(pulls)
}

// Old retained observations have no carrier. A new carrier must exactly
// retain the affected native run identities, never invented comparison proof.
func (in ActionsHeadInventory) validComparisonUncertainty() bool {
	if in.ComparisonUncertainty == nil {
		return true
	}
	expected, ok := comparisonUncertaintyForInventory(in)
	return ok && reflect.DeepEqual(in.ComparisonUncertainty, expected)
}

func (in ActionsHeadInventory) comparisonWorkflowHeld(workflowID int64) bool {
	// Named and scoped stack proof require current complete native evidence.
	// Do not infer that a missing historical carrier proves no competition.
	expected, ok := comparisonUncertaintyForInventory(in)
	if !ok || !in.validComparisonUncertainty() {
		return true
	}
	for _, hold := range expected {
		if hold.affectsWorkflow(in.RepositoryID, in.Repository, in.HeadSHA, workflowID) {
			return true
		}
	}
	return false
}
