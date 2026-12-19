package instancehealth

import (
	"maps"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// branchWriteFence prevents observations taken against a changed roster from
// opening or resolving an issue independently of its metadata and notices.
func branchWriteFence(before, after []core.ProjectBranchWatch, unreadableBefore, unreadableAfter map[string]bool) (map[string]bool, map[string]bool) {
	held := map[string]bool{}
	maps.Copy(held, unreadableBefore)
	maps.Copy(held, unreadableAfter)
	old := map[string]core.ProjectBranchWatch{}
	current := map[string]bool{}
	for _, w := range before {
		old[w.ProjectID] = w
	}
	for _, w := range after {
		prev, seen := old[w.ProjectID]
		if !seen || prev.RepositoryID != w.RepositoryID || prev.Repository != w.Repository || prev.Revision != w.Revision || !slices.Equal(prev.Branches, w.Branches) {
			held[w.ProjectID] = true
		}
		delete(old, w.ProjectID)
		for _, branch := range w.Branches {
			current[branchSubject(w.ProjectID, branch)] = true
		}
	}
	for project := range old {
		held[project] = true
	}
	return current, held
}

func heldBranchSubject(subject string, held map[string]bool) bool {
	if project, _, ok := strings.Cut(subject, " "); ok {
		return held[project]
	}
	// A legacy display may truncate the entire project ID. Its original project
	// is ambiguous, so hold it when any held ID has exactly that display prefix.
	for project := range held {
		if len(project) >= 160 && short(project, 160) == subject {
			return true
		}
	}
	return false
}
