package reviewexec

import "strings"

// MergeGateHoldText words the merge gate's review reasons, as posted on the
// test merge's status and shown beside a missing gate check. failed marks
// reasons the gate reports as failure rather than pending.
func MergeGateHoldText(reasons []string) (text string, failed bool) {
	messages := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		var message string
		switch reason {
		case "review_rounds_pending":
			message = "required reviews are still due"
		case "review_evidence_pending":
			message = "a finished review still needs its result or findings dealt with"
		case "review_operation_pending":
			message = "a review is running or queued"
		case "routed_findings_pending":
			message, failed = "findings sent here from other PRs still need dealing with", true
		case "source_obligations_pending":
			message, failed = "review work carried over to this PR is unfinished", true
		case "review_configuration_changed":
			message, failed = "review settings changed during the check; it will check again", true
		case "review_policy_unconfigured":
			message, failed = "this project's review settings are missing or incomplete", true
		default:
			message = "a review hold this version of FireController cannot name"
		}
		messages = append(messages, message)
	}
	return strings.Join(messages, ", "), failed
}
