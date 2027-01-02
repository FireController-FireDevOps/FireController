package reviewprovider

import (
	"context"
	"net/http"
	"strconv"
	"strings"
)

// A display comparison stamp is diagnostic only; it is not trusted
// run-owned comparison evidence.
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

// ActionsRunsForComparison retains native run evidence and records scoped
// comparison uncertainty instead of discarding competing runs.
func (g *GitHub) ActionsRunsForComparison(ctx context.Context, target CITarget, sha string) (ActionsHeadInventory, error) {
	in, err := g.ActionsRunsForHead(ctx, target.Repository, target.RepositoryID, sha)
	if err != nil || sha != target.HeadSHA {
		return in, err
	}
	return in.forComparison(target)
}

func (in ActionsHeadInventory) forComparison(_ CITarget) (ActionsHeadInventory, error) {
	// Retain all native runs. Display metadata cannot prove that another
	// run belongs to a different comparison and therefore may be discarded.
	if _, err := LatestActionsRuns(in); err != nil {
		return ActionsHeadInventory{}, err
	}
	uncertainty, ok := comparisonUncertaintyForInventory(in)
	if !ok {
		return ActionsHeadInventory{}, invalidResponse(false, http.StatusOK)
	}
	in.ComparisonUncertainty = uncertainty
	return in, nil
}

func (in ActionsHeadInventory) comparisonResults(results CIResultInventory) CIResultInventory {
	// Comparison ambiguity is a scoped hold, never evidence removal.
	return results
}
