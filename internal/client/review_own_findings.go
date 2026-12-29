package client

import (
	"fmt"
	"strings"
)

// EvidenceID identifies native evidence or a worker-recorded review run.
type OwnFindingRef struct {
	EvidenceID string `json:"evidence_id"`
	Finding    int64  `json:"finding"`
}

const maxOwnFindingRefs = 5

func validOwnFindingRefs(count int64, items []OwnFindingRef) bool {
	if count < 0 || count > maxIncomingRoutePending || len(items) > maxOwnFindingRefs || int64(len(items)) > count || count > 0 && len(items) == 0 {
		return false
	}
	for _, item := range items {
		if (!validReviewOpaqueID(item.EvidenceID, "review_evidence_") && !validReviewRunID(item.EvidenceID)) || item.Finding < 0 || item.Finding > 99 {
			return false
		}
	}
	return true
}

// OwnPendingFixesAction tells the PR's worker that its own accepted findings
// still need fix evidence. Finalized review counts do not wait for fixes, so a
// finalized review is not a finished PR. Empty when none are pending.
func OwnPendingFixesAction(number, pending int64, items []OwnFindingRef) string {
	if number < 1 || pending < 1 {
		return ""
	}
	noun := "findings have"
	if pending == 1 {
		noun = "finding has"
	}
	named := make([]string, 0, len(items))
	for _, item := range items {
		named = append(named, fmt.Sprintf("%s finding %d", item.EvidenceID, item.Finding))
	}
	more := ""
	if int64(len(items)) < pending {
		more = fmt.Sprintf(" (first %d listed)", len(items))
	}
	return fmt.Sprintf("%d accepted %s no fix recorded on PR #%d: %s%s. This PR is not done until each is fixed. %s reviews adjudication EVIDENCE_ID (MCP review_adjudication_read), then record the fix, once it's pushed, with reviews fix (review_finding_fix) or reviews operational-fix (review_finding_operational_fix); reviews operations --pr %d --all (MCP review_operations_list with pull_number: %d, status: \"all\") includes completed operations; page as needed to locate results still needing fixes.", pending, noun, number, strings.Join(named, ", "), more, ownFindingInstructions(items), number, number)
}

// OwnUndecidedFindingsAction tells the PR's worker that its own review
// findings still need a decision; such a review cannot finalize. Empty when
// none are undecided.
func OwnUndecidedFindingsAction(number, pending int64, items []OwnFindingRef) string {
	if number < 1 || pending < 1 {
		return ""
	}
	noun := "findings have"
	if pending == 1 {
		noun = "finding has"
	}
	named := make([]string, 0, len(items))
	for _, item := range items {
		named = append(named, fmt.Sprintf("%s finding %d", item.EvidenceID, item.Finding))
	}
	more := ""
	if int64(len(items)) < pending {
		more = fmt.Sprintf(" (first %d listed)", len(items))
	}
	return fmt.Sprintf("%d of PR #%d's own review %s no decision yet: %s%s. This PR is not done until each is decided (and fixed if accepted); an undecided review never finalizes. %s reviews evidence EVIDENCE_ID (MCP review_evidence_read), then decide with reviews decide / decide-batch (review_finding_decide / review_findings_decide).", pending, number, noun, strings.Join(named, ", "), more, ownFindingInstructions(items))
}

func ownFindingInstructions(items []OwnFindingRef) string {
	for _, item := range items {
		if validReviewRunID(item.EvidenceID) {
			return "For review_run_ IDs use reviews subagent-read and subagent-update (review_subagent_read, review_subagent_update). For review_evidence_ IDs use"
		}
	}
	return "Read each with"
}
