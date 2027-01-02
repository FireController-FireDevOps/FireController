package reviewprovider

import (
	"context"
	"slices"
	"strconv"
	"strings"
)

// GitHub can rewrite pull_requests[].base.sha on old runs when the PR moves.
// The workflow's event title stays fixed. Keep only a complete comparison
// suffix for this head, never the title or an inferred PR association.
type runComparison struct {
	pull int64
	base string
}

func eventComparison(raw githubActionsRun) runComparison {
	if raw.Event != "pull_request" {
		return runComparison{}
	}
	fields := strings.Fields(raw.DisplayTitle)
	if len(fields) < 3 || fields[len(fields)-1] != "head-"+raw.HeadSHA {
		return runComparison{}
	}
	number, ok := strings.CutPrefix(fields[len(fields)-3], "pr-")
	base, stamped := strings.CutPrefix(fields[len(fields)-2], "base-")
	n, err := strconv.ParseInt(number, 10, 64)
	if !ok || !stamped || !lowerCISHA(base) || err != nil || !validPullNumber(n) || strconv.FormatInt(n, 10) != number {
		return runComparison{}
	}
	return runComparison{n, base}
}

// ActionsRunsForComparison scopes only competing PR runs. An old run alone
// still follows the branch policy. Untagged runs and other events continue
// to compete normally, including newer skipped and pending suites.
func (g *GitHub) ActionsRunsForComparison(ctx context.Context, target CITarget, sha string) (ActionsHeadInventory, error) {
	in, err := g.ActionsRunsForHead(ctx, target.Repository, target.RepositoryID, sha)
	if err != nil || sha != target.HeadSHA {
		return in, err
	}
	return in.forComparison(target)
}

func (in ActionsHeadInventory) forComparison(target CITarget) (ActionsHeadInventory, error) {
	matching := map[int64]bool{}
	for _, r := range in.Runs {
		if r.comparison.pull != 0 && r.comparison == (runComparison{target.PullNumber, target.BaseSHA}) {
			matching[r.WorkflowID] = true
		}
	}
	if len(matching) == 0 {
		return in, nil
	}
	excluded := map[int64]int64{}
	for _, r := range in.Runs {
		if matching[r.WorkflowID] && r.comparison.pull == target.PullNumber && r.comparison.base != target.BaseSHA {
			excluded[r.CheckSuiteID] = r.WorkflowID
		}
	}
	if len(excluded) == 0 {
		return in, nil
	}
	// Validate the full inventory before excluding any suite, notably duplicate IDs.
	if _, err := LatestActionsRuns(in); err != nil {
		return ActionsHeadInventory{}, err
	}
	in.otherBaseSuites = excluded
	in.Runs = slices.DeleteFunc(slices.Clone(in.Runs), func(r ActionsHeadRun) bool { return excluded[r.CheckSuiteID] != 0 })
	return in, nil
}

// Remove a superseded check only if the same workflow, App and context are
// still represented. Otherwise keep the orphan check unproven, so a commit
// status alone cannot fill a missing gate. Never edit a shared cohort read.
func (in ActionsHeadInventory) comparisonResults(results CIResultInventory) CIResultInventory {
	if len(in.otherBaseSuites) == 0 {
		return results
	}
	type key struct {
		workflow, app int64
		name          string
	}
	workflows := map[int64]int64{}
	for _, r := range in.Runs {
		workflows[r.CheckSuiteID] = r.WorkflowID
	}
	kept := map[key]bool{}
	for _, c := range results.Checks {
		if w := workflows[c.SuiteID]; w != 0 && !c.NameDisplayOnly {
			kept[key{w, c.AppID, c.Name}] = true
		}
	}
	results.Checks = slices.DeleteFunc(slices.Clone(results.Checks), func(c CICheckRun) bool {
		return !c.NameDisplayOnly && kept[key{in.otherBaseSuites[c.SuiteID], c.AppID, c.Name}]
	})
	return results
}
