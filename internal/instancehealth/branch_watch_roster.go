package instancehealth

import (
	"strings"
)

// A retained display subject normally keeps its whole project ID. A legacy
// long ID can take the entire shortened prefix; in that case hold an ambiguous
// hashed subject rather than inferring removal from a partial roster.
func unreadableBranchIssueProject(subject string, unreadable map[string]bool) bool {
	project, _, separated := strings.Cut(subject, " ")
	if separated {
		return unreadable[project]
	}
	digestAt := strings.LastIndexByte(subject, ':')
	if digestAt < 0 || len(subject)-digestAt-1 != 64 {
		return false
	}
	for project := range unreadable {
		if len(project) >= 90 && short(project, 90) == subject[:digestAt] {
			return true
		}
	}
	return false
}
