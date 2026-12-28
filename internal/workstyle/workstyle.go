package workstyle

import (
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	model "github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
	"strings"
)

func mainBranch(shape reviewprovider.WorkingShape, values map[string]string) string {
	if shape.MainBranch != "" {
		return shape.MainBranch
	}
	for part := range strings.SplitSeq(values[settingsmodel.WatchedBranches], ",") {
		if part = strings.TrimSpace(part); part != "" && part != values[settingsmodel.IntegrationBranch] {
			return part
		}
	}
	return model.DefaultMain
}

func pushBranch(asked string, shape reviewprovider.WorkingShape, values map[string]string) string {
	for _, branch := range []string{asked, values[settingsmodel.IntegrationBranch], shape.DevelopBranch} {
		if branch != "" {
			return branch
		}
	}
	return model.DefaultBranch
}

func suggest(shape reviewprovider.WorkingShape, known bool) *model.Suggestion {
	switch {
	case !known:
		return nil
	case shape.DevelopBranch != "":
		return &model.Suggestion{Style: model.Develop, Reason: "This repository has a " + shape.DevelopBranch + " branch with work that isn't in " + shape.MainBranch + " yet."}
	case shape.StackedPulls:
		return &model.Suggestion{Style: model.Stacked, Reason: "Some open PRs here build on each other."}
	case shape.AllPulls:
		return &model.Suggestion{Style: model.Simple, Reason: "This repository has no develop branch with unmerged work, and its open PRs don't build on each other."}
	}
	return nil
}
