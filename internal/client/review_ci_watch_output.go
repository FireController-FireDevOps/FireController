package client

import "fmt"

// These fields explain a read result after wire validation. The transport DTO,
// original source pins, check facts and observation timestamps stay unchanged.
type CIWatchTargetOutput struct {
	CIWatchTargetResult
	Phase      string                     `json:"phase,omitempty"`
	Diagnostic *ReviewOperationDiagnostic `json:"diagnostic,omitempty"`
	// A Hosted review runs on this PR, independent of the CI verdict.
	HostedReviewAction string `json:"hosted_review_action,omitempty"`
	// Open incoming routes are review work on this PR, independent of the CI verdict.
	IncomingRoutesAction string `json:"incoming_routes_action,omitempty"`
	// The PR's own accepted findings without a fix, independent of the CI verdict.
	OwnPendingFixesAction string `json:"own_pending_fixes_action,omitempty"`
	// The PR's own undecided findings, independent of the CI verdict.
	OwnUndecidedFindingsAction string `json:"own_undecided_findings_action,omitempty"`
	// Set only when a return-on-start wait enrolled (or tried to) a success notice.
	SuccessNotice *CISuccessNotice `json:"success_notice,omitempty"`
}

type CIWatchOutput struct {
	CIWatchResult
	AllTargetsPassed bool                  `json:"all_targets_passed"`
	Targets          []CIWatchTargetOutput `json:"targets"`
}

func AgentCIWatch(value CIWatchResult) CIWatchOutput {
	out := CIWatchOutput{CIWatchResult: value, Targets: make([]CIWatchTargetOutput, 0, len(value.Targets)), AllTargetsPassed: len(value.Targets) > 0}
	for _, item := range value.Targets {
		out.AllTargetsPassed = out.AllTargetsPassed && item.State == "passed"
		phase, diagnostic := ciWatchDiagnostic(item)
		if diagnostic != nil && item.ObservationKey != "" && (item.WaitingForChange || len(item.WorkflowFailures) > 0) {
			copy := *diagnostic
			copy.NextAction += " This response ended the subscription. If changed evidence is still needed, start another bounded CI wait with observation_key as after_observation_key. Every new wait requires a fresh observation, even when the key is omitted, and may return pending without observed evidence if collection has not completed before the wait ends. In it, retain the head pin and workflow selection, and send returned observed_base_sha as base_sha if the original target omitted base_sha."
			diagnostic = &copy
		}
		if len(item.WorkflowObservations) > 0 || len(item.WorkflowFailures) > 0 {
			limit := " Failure rows identify the exact run/current attempt with a proven failed execution; this may precede newer runs that explicitly skipped that job. Missing workflow details and absent failure rows do not certify that other jobs were checked."
			for _, row := range item.WorkflowFailures {
				if row.Basis == "historical_same_head_failure_supersession_unproven" {
					limit = " Failure rows identify real failed jobs in the supplied run/current numbered attempt. A historical row leaves latest-job coverage or supersession unproven; unlabelled earlier rows require the proven skipped-job chain. Missing workflow details and absent failure rows do not certify that other jobs were checked."
					break
				}
			}
			if len(item.WorkflowObservations) > 0 {
				limit = " Selected workflow observations cover only the latest run/current attempt, not older runs or all jobs; absent failure rows do not certify that jobs were checked."
			}
			if diagnostic != nil {
				copy := *diagnostic
				copy.Explanation += limit
				diagnostic = &copy
			}
		}
		out.Targets = append(out.Targets, CIWatchTargetOutput{item, phase, diagnostic, HostedReviewAction(item.PullNumber, item.HostedReviewRunning), IncomingRoutesAction(item.PullNumber, item.IncomingRoutesPending), OwnPendingFixesAction(item.PullNumber, item.OwnPendingFixes, item.OwnPendingFixItems), OwnUndecidedFindingsAction(item.PullNumber, item.OwnUndecidedFindings, item.OwnUndecidedItems), nil})
	}
	return out
}

// HostedReviewAction tells the PR's worker to hold a push that would stop the
// Hosted review running on it. Empty when none is running.
func HostedReviewAction(number int64, running bool) string {
	if number < 1 || !running {
		return ""
	}
	return fmt.Sprintf("Hosted review running on PR #%d. Hold pushes, retargets and restacks until it ends, unless it can't wait. If you do push or retarget, that review is wasted, and FireController asks for it again by itself within the usual limits; don't ask as well. If you do not yet have an event_cursor, read a snapshot with reviews watch --pr %d (MCP wait_for_reviews with pull_number: %d). Then wait with reviews watch --pr %d --after EVENT_CURSOR (MCP wait_for_reviews with after set to event_cursor); retain the same filters and use each returned event_cursor for subsequent waits.", number, number, number, number)
}

// IncomingRoutesAction tells the PR's worker that findings routed to this PR
// from other PRs still need a decision or fix proof. Empty when none are open.
func IncomingRoutesAction(number, pending int64) string {
	if number < 1 || pending < 1 {
		return ""
	}
	noun := "findings are"
	if pending == 1 {
		noun = "finding is"
	}
	return fmt.Sprintf("%d incoming routed %s open on PR #%d. This PR is not done until each is decided (and fixed if accepted). List them with reviews routes --pr %d (MCP review_routes_list), then use reviews route-decide / route-fix (review_route_decide / review_route_fix).", pending, noun, number, number)
}

func ciWatchDiagnostic(item CIWatchTargetResult) (string, *ReviewOperationDiagnostic) {
	if len(item.WorkflowFailures) > 0 {
		historical := 0
		for _, row := range item.WorkflowFailures {
			if row.Basis == "historical_same_head_failure_supersession_unproven" {
				historical++
			}
		}
		if historical > 0 {
			phase := "workflow_failure"
			if item.WaitingForChange {
				phase = "waiting_for_change"
			}
			explanation := "Confirmed job failure on this pinned PR head. Labelled historical rows identify failed jobs in earlier runs' current numbered attempts. Newer runs have not proven whether they reran or replaced those failed jobs; these rows do not prove that the latest/current comparison still fails. Their run base is unknown. Required CI keeps its separate pending or unproven result, without coverage credit."
			if historical < len(item.WorkflowFailures) {
				explanation += " Unlabelled rows retain the ordinary proven failure-attention meaning."
			}
			action := "Inspect the supplied historical workflow/run/attempt/job IDs for the actual failure; verify or fix it without treating metadata-only success as repair. Reuse observation_key as after_observation_key to wait quietly for changed evidence. Do not rerun CI or change required gates solely to clear this historical signal."
			if item.Reason == "ci_merge_base_mismatch" {
				action += " First allow GitHub to regenerate the current test merge after a retarget or base update; collect a later source refresh. If the mismatch persists with a stable live base, reconcile the actual PR/base comparison through the repository's normal authorized workflow before expecting current required CI."
			}
			return phase, &ReviewOperationDiagnostic{explanation, action}
		}
		if item.WorkflowAttentionBasis == "head_only_current_comparison_unproven" {
			phase := "workflow_failure"
			if item.WaitingForChange {
				phase = "waiting_for_change"
			}
			return phase, &ReviewOperationDiagnostic{"A failed job was observed on this same pinned PR head. The workflow run's base/merge comparison is unknown; current required CI remains unproven because its test-merge base does not match the live branch. This is repair attention, not a current-comparison failure or CI credit.", "Inspect the supplied workflow/run/attempt/job IDs for the failure. Keep the source pins and required-CI refusal; do not treat a metadata-only green run as proof of repair. Reuse observation_key as after_observation_key to await changed attention quietly. First allow GitHub to regenerate the current test merge after a retarget or base update; collect a later source refresh. If the mismatch persists with a stable live base, reconcile the actual PR/base comparison through the repository's normal authorized workflow before expecting current required CI."}
		}
		if item.WaitingForChange {
			return "waiting_for_change", &ReviewOperationDiagnostic{"An explicitly selected workflow still has the failed job identified by after_observation_key. The required gate remains pending; no changed facts were observed before this response.", "Retain the original source comparison and workflow selection when rearming. No CI rerun or required-check change was requested."}
		}
		return "workflow_failure", &ReviewOperationDiagnostic{"A job in an explicitly selected workflow failed while required CI remains pending. This is early repair attention, not proof that the required aggregate gate failed.", "Inspect the supplied workflow, run, attempt and job IDs. To await changed facts after handling this signal, reuse observation_key as after_observation_key with the same pins and workflow selection."}
	}
	if item.WaitingForChange && item.State == "passed" {
		return "waiting_for_change", &ReviewOperationDiagnostic{"Required CI passed as of observed_at with the proof identified by after_observation_key. No changed terminal evidence was observed before this response; the passing checks remain observed facts, not a guarantee that CI will stay passed.", "Retain the original source comparison when rearming. Pending checks alone do not wake this terminal wait. Changed passing proof, failure or selected workflow attention returns normally; this never reruns CI."}
	}
	if item.WaitingForChange {
		return "waiting_for_change", &ReviewOperationDiagnostic{"Required CI still has the failure identified by after_observation_key. No changed result was observed before this response; the failed checks remain observed facts.", "Retain the original source comparison when rearming. A changed failure or a pass will return normally; this never reruns CI."}
	}
	if item.FailedWithoutCodeChange {
		return "failed_without_code_change", &ReviewOperationDiagnostic{"Required CI failed on a new run after this same head and base had already passed, so the code did not change in between. A title or description edit, a label or a reopen can start such a run. The failure still blocks the merge.", "Read the failed job before changing code: the cause is likely the edit itself or an unreliable check. A passing rerun arrives as an inbox message."}
	}
	if item.State != "pending" {
		return "", nil
	}
	if job := item.MainJob; job != nil {
		explanation := map[string]string{
			"queued":             "The exact workflow run is queued; the selected job has not been observed.",
			"waiting_for_runner": "The exact named GitHub job reports queued. Runner availability and start time are not known.",
			"running":            "The exact named job is running; required CI has not passed.",
			"completed":          "The exact named job completed; required CI still has its separate pending verdict.",
			"not_observed":       "The run is known but no exact selected job status was proven.",
		}[job.Status]
		if job.PRAttribution != "exact_pr_comparison" {
			explanation += " The run's association with the current PR comparison is unproven."
		}
		action := "Open main_job.run_url for this attempt. "
		if job.Status == "running" {
			action += "To wait for the required verdict, omit return_on_start. "
		}
		return job.Status, &ReviewOperationDiagnostic{explanation, action + ciWatchContinuation(item) + " This did not rerun CI."}
	}
	phase, explanation := "observation_unproven", "The controller has not established a current required-CI result. Zero counts do not mean no checks are required or that CI passed; any collected counts remain informational."
	// The exact stack test-merge producer shares this reason with a watch
	// that has not been observed. Only the former carries observed pending checks.
	observedStackPending := item.Selection == "test_merge" && item.CICommitSHA != "" &&
		item.ObservedHeadSHA != "" && item.ObservedHeadSHA == item.HeadSHA &&
		item.ObservedBaseSHA != "" && (item.BaseSHA == "" || item.ObservedBaseSHA == item.BaseSHA) &&
		item.ObservedAt != "" && item.Pending > 0 && item.Failed == 0 && item.Unproven == 0
	switch {
	case item.Reason == "ci_watch_check_pending" && !observedStackPending:
		phase, explanation = "not_observed", "The controller has not completed a fresh CI observation for this watch. Zero counts and an empty checks list mean unknown, not that no checks are required."
	case item.Reason == "ci_watch_refresh_pending":
		phase, explanation = "refreshing", "A newer controller check has been requested but has not completed. Any earlier counts and checks are informational until that refresh completes."
	case oneReviewOf(item.Reason, "ci_merge_base_mismatch", "ci_merge_identity_unproven", "ci_merge_pending", "ci_later_rerun_unproven",
		"ci_provider_observation_changed_assessment", "ci_provider_observation_changed_head_results", "ci_provider_observation_changed_merge_results", "ci_provider_observation_changed_results_recheck", "ci_provider_observation_changed_merge_results_recheck",
		"ci_provider_inventory_incomplete", "ci_provider_inventory_incomplete_head_results", "ci_provider_inventory_incomplete_merge_results", "ci_provider_inventory_incomplete_results_recheck", "ci_provider_inventory_incomplete_merge_results_recheck",
		"ci_provider_invalid_response_head_results", "ci_provider_invalid_response_merge_results", "ci_provider_invalid_response_results_recheck", "ci_provider_invalid_response_merge_results_recheck", "ci_provider_invalid_response_assessment",
		"ci_provider_invalid_response_check_run_time_order", "ci_provider_invalid_response_head_results_check_run_time_order", "ci_provider_invalid_response_merge_results_check_run_time_order", "ci_provider_invalid_response_results_recheck_check_run_time_order", "ci_provider_invalid_response_merge_results_recheck_check_run_time_order"):
		if diagnostic := AgentReviewCI(ReviewSourceCIAssessment{State: "unproven", Reason: item.Reason, Target: ReviewSourceObservation{HeadSHA: item.ObservedHeadSHA, BaseSHA: item.ObservedBaseSHA}, MergeBaseMismatch: item.MergeBaseMismatch}).Diagnostic; diagnostic != nil {
			return "observation_unproven", &ReviewOperationDiagnostic{diagnostic.Explanation, diagnostic.NextAction}
		}
	case item.Reason == "ci_observation_changed":
		// Retained counts are informational until a coherent observation exists.
	case item.ObservedAt != "" && item.Unproven > 0:
		phase, explanation = "checks_unproven", "The latest observation is missing required-check evidence or could not verify it as of observed_at. Inspect the listed check contexts and reasons; this is not a CI pass."
	case item.ObservedAt != "" && item.Pending > 0:
		if diagnostic := pendingCommitStatusDiagnostic(item.Checks); diagnostic != nil {
			return "checks_pending", &ReviewOperationDiagnostic{diagnostic.Explanation, diagnostic.NextAction + " This bounded wait has ended. " + ciWatchContinuation(item)}
		}
		phase, explanation = "checks_pending", "The latest observation reports required GitHub checks still pending as of observed_at. Inspect the listed check contexts and statuses."
	}
	return phase, &ReviewOperationDiagnostic{explanation, ciWatchContinuation(item)}
}

// ciWatchResultFollows keeps a worker from waiting again only to hear the
// result; docs/ci-wait.md, "The result after a wait ends", has the conditions.
const ciWatchResultFollows = "If this is the current head of a queued PR and your login can write, CI's result reaches your inbox by itself when it settles, so end your turn or do other work instead of waiting again."

func ciWatchContinuation(item CIWatchTargetResult) string {
	action := ciWatchResultFollows + " To look again anyway, start another bounded CI wait: retain the head pin and workflow selection."
	if item.BaseSHA != "" {
		return action + " Keep the original base_sha."
	}
	if item.ObservedHeadSHA == item.HeadSHA && controlHex(item.HeadSHA, 40) && controlHex(item.ObservedBaseSHA, 40) && item.ObservedAt != "" {
		return action + " Send the returned observed_base_sha as base_sha to retain the original comparison."
	}
	return action + " No exact original base was established in this result; verify the original comparison and supply an explicit base_sha before continuing."
}
