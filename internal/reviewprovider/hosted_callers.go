package reviewprovider

import (
	"slices"
	"strings"
)

// HasVisibleHostedReviewCommand reports a CodeRabbit review command that a
// comment really gives, not one it quotes, hides or shows as code.
func HasVisibleHostedReviewCommand(body string) bool {
	return publicationHasReviewCommand(body)
}

// FindingsMissing reports an import that warns some of the review's findings
// may not have been read. Callers that cannot hold a merge on that warning
// must treat the inventory as incomplete.
func (i HostedFindingInventory) FindingsMissing() bool {
	return slices.ContainsFunc(i.CoverageLimits, func(limit string) bool {
		return strings.HasSuffix(limit, HostedFindingsMissing)
	})
}
