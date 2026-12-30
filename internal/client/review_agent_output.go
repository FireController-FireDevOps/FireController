package client

import "fmt"

type ReviewOperationDiagnostic struct {
	Explanation string `json:"explanation"`
	NextAction  string `json:"next_action"`
}
type ReviewSelectionOutput struct {
	ReviewRunState
	Operation  *ReviewOperationOutput     `json:"operation,omitempty"`
	Diagnostic *ReviewOperationDiagnostic `json:"diagnostic,omitempty"`
}

func AgentReviewSelection(value ReviewRunState) ReviewSelectionOutput {
	out := ReviewSelectionOutput{ReviewRunState: value}
	if value.Selection.State == "held" && value.Selection.OperationID == "" && value.Operation == nil {
		out.Diagnostic = selectionSourceDiagnostic(value.Selection.Reason)
	}
	if value.Operation != nil {
		op := AgentReviewOperation(*value.Operation)
		out.Operation = &op
	}
	return out
}

func draftReadinessDiagnostic() *ReviewOperationDiagnostic {
	return &ReviewOperationDiagnostic{"A source check observed the PR as a GitHub Draft. Draft marks initial review readiness; it does not erase earned review progress.", "After marking the PR ready for review, if this review remains authorized, use one fresh request with a new key and current configuration/head. The old key replays this terminal hold. Do not reset rounds, grant extra reviews or retry automatically; normal admission and provider checks still apply."}
}

func selectionSourceDiagnostic(reason string) *ReviewOperationDiagnostic {
	if reason == "pull_draft" {
		return draftReadinessDiagnostic()
	}
	if hint := heldSchedulingDiagnostic(reason); hint != nil {
		return hint
	}
	if reason == "predecessor_unfinished" {
		return &ReviewOperationDiagnostic{
			"A predecessor in the PR stack has not met this channel's admission requirements. This selection created no review operation.",
			"Use reviews source-assess on the target and follow its parent PR chain to find the unfinished work. Address it before making a fresh authorized selection.",
		}
	}
	var explanation string
	switch reason {
	case "source_budget_exhausted":
		explanation = "Selection exhausted its source-acquisition budget before establishing the target; this is not provider quota exhaustion."
	case "source_fetch_timeout":
		explanation = "A required source fetch timed out before selection established the target."
	case "source_rate_limited":
		explanation = "A required source read was rate limited; this selection retains no exact retry deadline."
	case "source_unauthorized":
		explanation = "The provider refused authorization for a required selection source read."
	case "source_not_found":
		explanation = "A required source lookup was not found; this does not identify the intended target as the missing PR."
	case "source_response_invalid":
		explanation = "A required source response failed validation."
	case "source_provider_unavailable":
		explanation = "A required source provider read could not be completed."
	case "source_unavailable":
		explanation = "The required source facts could not be established. This historical selection did not retain its exact failure cause; do not infer a timeout, quota or authorization failure."
	default:
		return nil
	}
	return &ReviewOperationDiagnostic{explanation, "This held selection is terminal and has no child operation. After addressing the source issue, if the review remains authorized, use one fresh reviews start / review_start with a new key and current configuration. The old key replays this hold. Keep pending selections and selected child operations on their original identities. No round reset or extra grant is needed; normal front, source and provider checks still apply."}
}

func AgentReviewRunResult(value ReviewRunResult) any {
	if value.Result != nil && value.Receipt == nil {
		return AgentReviewSelection(*value.Result)
	}
	return value
}

// Retained wait guidance preserves the original request and never starts work.
type ReviewOperationOutput struct {
	ReviewOperation
	Diagnostic *ReviewOperationDiagnostic `json:"diagnostic,omitempty"`
}
type ReviewOperationStatusOutput struct {
	ReviewOperationStatus
	Diagnostic *ReviewOperationDiagnostic `json:"diagnostic,omitempty"`
}

func retainedWaitDiagnostic(wait *ReviewOperationWait, channel, state, reason, queuedCause string, reservation *queuedReservation, refusal *ReviewSourceRefusal, selected int64) *ReviewOperationDiagnostic {
	queuedCause = queuedCauseForChannel(queuedCause, channel)
	// A retained source retry is historical wait evidence, not a reason
	// to hide a concrete current queue blocker. An explicit operation pause
	// still takes priority; generic scheduling and cooldown explanations may
	// describe the same retained retry, so keep the retry diagnostic for them.
	if state == "queued" && wait != nil && !wait.Paused && wait.SourceRetry != nil &&
		queuedCause != "cooldown" && queuedCause != "awaiting_scheduler" {
		if hint := queuedOperationDiagnostic(queuedCause, reservation); hint != nil {
			hint.Explanation += " The recorded source-retry deadline is retained; it is not a promised start time."
			return hint
		}
	}
	// A pause and a retained retry for the same cause outrank scheduling hints.
	if wait != nil && (state != "queued" || wait.Paused || wait.SourceRetry != nil || queuedCause == "" || channel == "cli" && (queuedCause == "cooldown" || queuedCause == "cli_quota_wait") || queuedCause == "cooldown" && reason == "source_rate_limit_wait") {
		if diagnostic := operationWaitDiagnostic(wait, channel); diagnostic != nil {
			return diagnostic
		}
	}
	if state == "queued" && channel == "cli" && queuedCause == "cli_quota_wait" {
		return &ReviewOperationDiagnostic{"This request is queued for shared CLI quota rechecks; no review is running.", "Keep this original request queued and continue other work. Do not submit a duplicate or reset rounds."}
	}
	if state == "queued" && queuedCause != "" {
		return queuedOperationDiagnostic(queuedCause, reservation)
	}
	if hint := hostedActivityDiagnostic(channel, state, reason); hint != nil {
		return hint
	}
	if hint := hostedAllowanceFailureDiagnostic(channel, state, reason); hint != nil {
		return hint
	}
	hint := agentReviewOperationDiagnostic(channel, state, reason)
	if state == "held" {
		switch reason {
		case "predecessor_unfinished":
			return predecessorUnfinishedDiagnostic(refusal, channel)
		case "parent_unavailable":
			return parentUnavailableDiagnostic(refusal)
		case "parent_moved", "predecessor_parent_moved":
			if refusal != nil {
				hint = parentComparisonDiagnostic(refusal, reason)
			}
			if reason == "predecessor_parent_moved" {
				return predecessorParentRecoveryDiagnostic(selected, hint)
			}
		}
	}
	return hint
}
func AgentReviewRequestResult(value ReviewRequestResult) any {
	if value.Receipt != nil && value.Operation == nil && value.Receipt.State == "queued" && value.queuedCause != "" {
		return struct {
			*ReviewRequestReceipt
			Diagnostic *ReviewOperationDiagnostic `json:"diagnostic"`
		}{value.Receipt, queuedOperationDiagnostic(value.queuedCause, value.queuedReservation)}
	}
	if value.Operation != nil && value.Receipt == nil {
		return AgentReviewOperation(*value.Operation)
	}
	return value
}

const genericHostedAllowanceCompactAction = "Read this same operation with diagnostics:true (CLI --diagnostics) for its original hosted_query link and retained source handles when available. Preserve the original request/key; do not reset limits or blindly repost."

func pendingEvidenceDiagnostic(v *ReviewPendingEvidence) *ReviewOperationDiagnostic {
	if len(v.Items) == 0 {
		return &ReviewOperationDiagnostic{"No current native-evidence blockers remain for this PR/channel. This is a current local assessment; the earlier held operation and its original reason remain unchanged.", "If the planned review remains authorized, use a new request with a fresh key and current configuration/head. All other admission and provider checks still apply; this read grants no review permission."}
	}
	return &ReviewOperationDiagnostic{"The pending_evidence items show the current local obligations for this PR and channel. evaluated_at is the time of this diagnostic read.", "Resolve the listed capture, finding, finalization, fix or receiving-route obligation through its existing controls. Read the referenced evidence/adjudication or route only when more context is needed. has_more means this is a bounded preview. The held operation remains terminal; do not reset controls, discard evidence or request another review to repair missing work."}
}

func deploymentDrainDiagnostic() *ReviewOperationDiagnostic {
	return &ReviewOperationDiagnostic{"The controller is draining new dispatch for deployment. Stored request and review state are unchanged.", "Continue other work and collect this same operation later. The replacement resumes queued work under the normal checks; do not submit a duplicate request or change review controls."}
}

// A deployment drain does not release an explicit operation pause. Keep the
// existing pause guidance, and describe the drain as an independent fact.
func queuedDeploymentDiagnostic(wait *ReviewOperationWait, channel string) *ReviewOperationDiagnostic {
	if wait == nil || !wait.Paused {
		return deploymentDrainDiagnostic()
	}
	hint := operationWaitDiagnostic(wait, channel)
	hint.Explanation += " The controller is also draining new dispatch for deployment."
	hint.NextAction += " Deployment completion does not resume this paused operation."
	return hint
}

func AgentReviewOperation(value ReviewOperation) ReviewOperationOutput {
	hint := retainedWaitDiagnostic(value.Wait, value.Channel, value.State, value.Reason, value.queuedCause, boundQueuedReservation(value.queuedReservation, value.ID, value.Channel), value.SourceRefusal, value.PullNumber)
	if hint != nil && value.Channel == "hosted" && value.State == "held" && value.Reason == "hosted_allowance_unproven" {
		const laterRequest = "No review trigger was authorized by this terminal hold. If the planned review remains authorized, one later fresh request/key rechecks current source, configuration, rounds and provider allowance. Do not directly repost the old query, reset limits or assume permission."
		if value.HostedQuery == nil {
			hint = &ReviewOperationDiagnostic{hint.Explanation, "No original query handle is available in this response. " + laterRequest}
		} else if value.HostedQuery.QueryURL != "" {
			hint = &ReviewOperationDiagnostic{hint.Explanation, "Open hosted_query.query_url to inspect this operation's original non-review query and adjacent provider reply. hosted_query records original retained handles, not current availability. Preserve the original request/key; do not reset limits or repost the query."}
		} else {
			hint = &ReviewOperationDiagnostic{hint.Explanation, "The original non-review query intent is retained but its posting was not confirmed. " + laterRequest}
		}
	}

	if value.PendingEvidence != nil {
		hint = pendingEvidenceDiagnostic(value.PendingEvidence)
	}
	if value.State == "queued" && value.deploymentDraining {
		hint = queuedDeploymentDiagnostic(value.Wait, value.Channel)
	}
	return ReviewOperationOutput{value, hint}
}
func AgentReviewOperationStatus(value ReviewOperationStatus) ReviewOperationStatusOutput {
	if value.Channel == "hosted" && value.State == "uncertain" && value.Stage == "uncertain" && value.Reason == "hosted_observation_pending" && value.AttemptID != "" && value.NextAction == "contact_controller_owner" {
		value.NextAction = "wait_for_observation"
	}
	if value.Channel == "hosted" && value.State == "held" && value.Reason == "target_changed" {
		value.NextAction = "qualify_current_target"
	}
	if value.Channel == "hosted" && (value.State == "held" && value.Reason == "hosted_allowance_cooldown" || (value.State == "held" || value.State == "failed") && value.Reason == "hosted_chat_cooldown") {
		value.NextAction = "new_request_after_cooldown"
	}
	out := ReviewOperationStatusOutput{value, retainedWaitDiagnostic(value.Wait, value.Channel, value.State, value.Reason, value.queuedCause, boundQueuedReservation(value.queuedReservation, value.ID, value.Channel), value.SourceRefusal, value.PullNumber)}
	if value.State == "completed" && value.Stage == "capture_blocked" && value.EvidenceID != "" && value.NextAction == "contact_controller_owner" {
		out.Diagnostic = &ReviewOperationDiagnostic{
			"The operation ended with retained evidence, but the capture does not establish a complete review.",
			"Give the controller owner the original operation, attempt and evidence IDs shown here. Do not count this status as a completed review or start a replacement based on it.",
		}
	}
	if value.State == "held" && value.Channel == "cli" && value.Reason == "allowance_exhausted" {
		out.NextAction = "retry_later_with_new_request"
	}

	if value.Channel == "hosted" && value.State == "held" && value.Reason == "hosted_allowance_unproven" && out.Diagnostic != nil {
		out.Diagnostic.NextAction = genericHostedAllowanceCompactAction
	}
	if value.Channel == "hosted" && value.State == "rate_limited" && value.Reason == "hosted_review_rate_limited" {
		out.NextAction = "retry_later_with_new_request"
	}
	if value.PendingEvidence != nil {
		out.Diagnostic = pendingEvidenceDiagnostic(value.PendingEvidence)
		out.NextAction = "resolve_pending_evidence"
		if len(value.PendingEvidence.Items) == 0 {
			out.NextAction = "new_request_if_authorized"
		}
	}
	if value.State == "queued" && value.deploymentDraining {
		out.Diagnostic = queuedDeploymentDiagnostic(value.Wait, value.Channel)
		// Preserve the canonical action of an explicitly paused operation.
		// Other incoming actions retain the existing drain projection.
		if value.Wait == nil || !value.Wait.Paused || value.NextAction != "resume_or_cancel" {
			out.NextAction = "wait_for_deployment"
		}
	}
	return out
}
func operationWaitDiagnostic(w *ReviewOperationWait, channel string) *ReviewOperationDiagnostic {
	if w.SourceRetry != nil {
		if w.Paused {
			return &ReviewOperationDiagnostic{"This source-rate-limited request is paused before review dispatch. Its original provider deadline is retained.", "Resume or cancel this same queued request with its current revision. Resume cannot shorten the source deadline or bypass fresh source and authorization checks."}
		}
		return &ReviewOperationDiagnostic{"GitHub rejected read-only source preparation with a proven retry deadline. This same request remains queued for a bounded automatic retry at or after source_retry.retry_not_before; no review is running.", "Keep the original request and continue other work. Do not submit a duplicate or reset rounds. The controller retries at most three times and rechecks source, authority and admission before any review dispatch."}
	}
	if channel == "cli" && w.RetryNotBefore != "" {
		if w.Paused {
			return &ReviewOperationDiagnostic{"This CLI request is paused before dispatch. Its comparison and quota-recheck schedule are retained; no review is running.", "Resume or cancel this same undispatched request with current revision/key. Resume preserves the comparison and still rechecks shared account quota and admission. It does not grant allowance or interrupt another review."}
		}
		return &ReviewOperationDiagnostic{"Included CLI quota was exhausted. This same request remains queued and automatically rechecks at or after retry_not_before, using bounded backoff shared across projects on the provider account. This is a server recheck time, not the provider reset or a promised start; no review is running.", "Keep this original request queued and continue other work. Pause/cancel only the undispatched request if needed; do not submit a duplicate or reset rounds. Before starting, the controller rechecks the pinned comparison, access, findings, publication safety and current allowance. A changed comparison is held for requalification rather than silently followed."}
	}
	scope, candidates := "", ""
	if w.RetryNotBefore != "" {
		scope = " This deadline schedules this request only; the provider limit’s scope across other PRs, repositories or accounts is unknown."
		candidates = " Other authorized candidates still need their own admission and fresh provider checks."
	}
	if w.Paused {
		retained := "Its review intent is retained; no retry deadline is recorded and no review is running."
		if w.RetryNotBefore != "" {
			retained = "Its retry deadline and review intent are retained; no review is running."
		}
		return &ReviewOperationDiagnostic{"This same operation is paused before provider dispatch. " + retained + scope, "Resume/cancel only this undispatched operation with current revision/key. Pause/resume cannot edit head or out-of-order intent. For an authorized replacement, follow review_operation_control guidance and respect any known cooldown; its timer is not transferred." + candidates}
	}
	if w.RetryNotBefore != "" {
		return &ReviewOperationDiagnostic{"The provider reported a cooldown. This same operation automatically rechecks admission and allowance at or after retry_not_before; the deadline is not a reserved start time or review completion." + scope, "Keep this request for automatic retry. For an authorized intent change, see queued-only review_operation_control cancellation (CLI reviews operation-control); respect the known cooldown because its timer is not transferred. Pause/resume cannot edit head or out-of-order intent." + candidates}
	}
	return nil
}

func agentReviewOperationDiagnostic(channel, state, reason string) *ReviewOperationDiagnostic {
	if channel == "hosted" && state == "rate_limited" && reason == "hosted_review_rate_limited" {
		return &ReviewOperationDiagnostic{"CodeRabbit rejected the original review trigger because its review rate limit was reached. This operation is terminal; no completed review or clean-round credit was recorded.", "Waiting on this operation will not start a review. Continue other work. If another review remains authorized, use one later fresh request/key with current configuration/head through normal allowance preflight. The rejection alone supplies no exact retry deadline. Do not repost this trigger, reset round controls or treat it as a completed review."}
	}

	if channel == "cli" && state == "queued" && reason == "cli_draft_wait" {
		return queuedOperationDiagnostic(reason)
	}
	if channel == "hosted" && state == "active" && (reason == "trigger_recovered" || reason == "trigger_recorded" || reason == "trigger_posted") {
		return &ReviewOperationDiagnostic{"The original Hosted review trigger was confirmed on GitHub. This proves delivery, not that CodeRabbit started or is still running. updated_at records a local state transition, not provider start or the last observation; pending observations need not change it.", "Keep the existing observer for this operation and use a bounded status wait while continuing other work. The service's driver/recovery path observes the same trigger without reposting. Use observer.last_check_at and observer.last_source_at for actual check freshness when available; observer.next_check_at is the current schedule, not an exact deadline or provider-start/finish ETA. Follow stage and evidence_id as results arrive; do not request another review, reset controls or infer a stuck provider from this reason's age alone."}
	}
	if channel == "hosted" && state == "failed" && reason == "target_superseded" {
		return &ReviewOperationDiagnostic{"The PR's commit or base branch changed, or the PR closed, and CodeRabbit stopped this review without a result. It used no round.", "Check the current Hosted operation and comparison before requesting another review. Don't push or change the base branch while a review runs."}
	}
	if state != "held" && !(channel == "hosted" && state == "failed" && reason == "hosted_chat_cooldown") {
		return nil
	}
	// A held operation's pause reason is historical; it does not establish the
	// current PR pause, and resuming cannot reopen it.
	if hint := heldSchedulingDiagnostic(reason); hint != nil {
		return hint
	}
	var explanation string
	switch reason {
	case "pull_draft":
		return draftReadinessDiagnostic()
	case "target_changed":
		if channel != "hosted" {
			return nil
		}
		return &ReviewOperationDiagnostic{"Preparation held because the PR no longer matches the requested open comparison. This terminal operation will not silently follow a newer head.", "Read current queue/source facts. If the review remains authorized, qualify the current open head, respect any known cooldown, then submit one fresh review_request with a new key and current configuration revision. The old key replays this hold; queued-only pause/resume cannot reopen or rebind it. A new request rechecks provider limits and does not transfer the old timer. Configured PR queue order is unchanged."}
	case "routed_findings_pending":
		return &ReviewOperationDiagnostic{
			"Incoming routed findings were still open on this PR when the review stopped before dispatch.",
			"Use reviews routes --pr NUMBER or the matching incoming-routes read tool to identify the obligations. Resolve them through the existing receiving workflow before another authorized review.",
		}
	case "review_evidence_pending":
		return &ReviewOperationDiagnostic{"Earlier native evidence in this PR/channel still needs capture, adjudication, finalization, fix proof or a routed receiving resolution. This held operation is terminal and completed no new review.", "Inspect the earlier operations, their evidence and any open routes on this PR. Resolve the actual retained obligation through its existing controls; an outgoing accepted route without fix proof can hold the source channel. Do not reset rounds, discard evidence or start another review to clear the hold."}
	case "project_file_limit":
		return &ReviewOperationDiagnostic{"This comparison exceeded the project's review file limit. The review did not start.", "Check the changed files against the current project limit. Coordinate a split with the PR owner before requesting another review. Replaying the held key returns the same result."}
	case "allowance_timeout":
		if channel != "cli" {
			return nil
		}
		return &ReviewOperationDiagnostic{"The included-allowance command did not complete within its configured allowance-check deadline (15 seconds by default). No review command was started and no review completed. This held operation is terminal. Missing allowance facts establish neither exhausted quota nor a provider outage; the next available retry time is unknown.", "Continue other work and avoid rapid retries. If the planned review remains authorized, make one later review_request with a fresh idempotency key and current configuration/head to recheck allowance through normal admission. The original key replays this hold; waiting on it will not resume it. Do not reset round controls, infer availability from local rounds or manually rerun the review. Repeated timeouts can be reported with the original operation/attempt IDs."}
	case "allowance_provider_lookup_failed":
		if channel != "cli" {
			return nil
		}
		return &ReviewOperationDiagnostic{"CodeRabbit reported that its allowance lookup failed. The controller could not verify included allowance within this preparation. No review started, and there is no confirmed retry time.", "If the review remains authorized, submit one later request for the current comparison through normal admission."}
	case "allowance_response_unproven":
		if channel != "cli" {
			return nil
		}
		return &ReviewOperationDiagnostic{"The CLI allowance command completed successfully, but its response could not be validated. No review command started during this preparation. This terminal hold does not establish a remaining balance, exhausted quota or a retry time.", "Continue other work and avoid rapid retries. If the planned review remains authorized, use one later review_request with a fresh idempotency key and current configuration/head for normal allowance checks. The original key replays this hold; waiting will not resume it. Do not reset controls or manually run the review. Report repeated failures with the original operation/attempt IDs."}
	case "allowance_exhausted":
		if channel != "cli" {
			return nil
		}
		return &ReviewOperationDiagnostic{"The provider's included CLI allowance was observed at zero before review execution. This is provider quota, not this PR's local round limit; this hold completed no review. The held operation is terminal.", "Continue other work and avoid rapid retries. A later authorized new review_request with a fresh key and current configuration/head rechecks admission and provider allowance; the old key replays this hold. No reset timestamp or earliest retry is established. If retained, full_capacity_in_ms estimates a full allowance pool, not the next available slot; absent timing means unknown. Do not reset PR controls or infer availability from unused local rounds."}
	case "hosted_chat_cooldown":
		if channel != "hosted" {
			return nil
		}
		return &ReviewOperationDiagnostic{"CodeRabbit's chat-message limit blocks Hosted requests on this account across all its repositories. This is separate from review allowance and CLI quota. No review was started by this stopped request. An automatic request retries by itself once the cooldown has passed and it is the front of the Hosted queue.", "Wait: do not post anything in CodeRabbit threads or request another review during the cooldown. A manual request needs one fresh request after the cooldown."}
	case "hosted_allowance_cooldown":
		if channel != "hosted" {
			return nil
		}
		return &ReviewOperationDiagnostic{"The provider reported a cooldown before a review trigger was posted. This held operation is terminal: replaying its key returns the same result, and there is no resume command for this hold. It does not reserve the next shared provider slot or retain a waiting queue position; other authorized requests can consume that slot.", "Respect the retained retry_not_before deadline; if absent, verify the provider's cooldown reply first. This deadline is an earliest recheck time, not a reserved start time. Once eligible and still authorized, submit one new review_request with a fresh idempotency key, current configuration revision and qualified head. Coordinate competing requests under the project's intended priority. Normal admission and provider limits still apply. Preserve this held operation; do not reset controls or use a fresh key for an unknown outcome."}
	case "parent_moved":
		explanation = "A checked PR's base and its direct parent branch differed. Older operations may report a selected PR or ancestor mismatch with this same reason; it does not identify the affected comparison."
	case "predecessor_parent_moved":
		explanation = "The selected PR's source check passed, but a parent/base mismatch was found while checking an ancestor."
	default:
		return nil
	}
	return &ReviewOperationDiagnostic{explanation, "Inspect the selected and ancestor comparisons and align the mismatched branch in its owning workflow. Verify the current comparison before requesting another review. Preserve review progress."}
}

func parentUnavailableDiagnostic(refusal *ReviewSourceRefusal) *ReviewOperationDiagnostic {
	explanation := "Preparation could not establish an open parent for a checked PR's base branch. This hold did not retain which comparison failed."
	if refusal != nil {
		explanation = fmt.Sprintf("Preparation could not establish an open parent for PR #%d's base branch %q. These are the original lookup facts, not a current source observation.", refusal.PullNumber, refusal.BaseRef)
	}
	return &ReviewOperationDiagnostic{explanation, "Inspect that base branch in its owning workflow; align or retarget it if its former parent merged. After the source is qualified, use a fresh key and current guards for the still-authorized review. No round reset or extra grant is required. Out-of-order requests still check the target's own parent."}
}

func predecessorUnfinishedDiagnostic(refusal *ReviewSourceRefusal, channel string) *ReviewOperationDiagnostic {
	explanation := "The selected review was held before provider dispatch by an ancestor dependency. The original blocking PR and specific cause were not retained; this does not identify unfinished findings on the selected PR."
	action := "Inspect the current scoped reviews queue and its ancestor chain. Current facts do not reconstruct the original hold."
	if refusal != nil {
		cause := "its native channel discovery was incomplete (pending evidence, incomplete configured rounds or missing coverage; not necessarily findings)"
		switch refusal.Cause {
		case "not_in_queue":
			cause = "it was absent from the configured execution queue"
		case "incoming_route_pending":
			cause = "it had an unresolved incoming receiving route"
		case "pull_draft":
			cause = "it was a draft pull request"
		}
		explanation = fmt.Sprintf("The selected review was held before provider dispatch by predecessor PR #%d because %s. These are original retained guard facts, not a current observation or a finding on the selected PR.", refusal.PullNumber, cause)
		action = fmt.Sprintf("Read reviews pull %d and reviews rounds read --pr %d --channel %s for current scoped PR and channel progress; follow their retained evidence, finding and route handles when needed. For not_in_queue, also read reviews execution and inspect its configured queue. These reads perform no provider refresh.", refusal.PullNumber, refusal.PullNumber, channel)
	}
	return &ReviewOperationDiagnostic{explanation, action + " This held operation is terminal. Any still-authorized new request needs a fresh key/current guards. The selected target's own source, evidence, policy and provider guards still apply. Do not automatically retry, reset rounds or invent historical facts."}
}

func parentComparisonDiagnostic(v *ReviewSourceRefusal, reason string) *ReviewOperationDiagnostic {
	checked := "selected PR"
	prefix := "Preparation checked "
	if reason == "predecessor_parent_moved" {
		checked = "ancestor PR"
		prefix = "The selected PR's source check passed; preparation checked "
	}
	explanation := fmt.Sprintf("%s%s #%d against parent PR #%d: original observed base %s differs from direct-parent head %s recorded at the check. These are retained facts, not a current observation.", prefix, checked, v.PullNumber, v.ParentPullNumber, v.ObservedBaseSHA, v.ExpectedParentSHA)
	action := fmt.Sprintf("Check current PR #%d, its live named base, direct parent PR #%d and ancestry. Align an actually mismatched link through its owning workflow. If the named base already matches the parent and the child includes it, GitHub PR metadata may be stale: the owning GitHub workflow may reapply that same existing base branch, then verify the returned head is unchanged and base matches the parent. Qualify the stable comparison afresh under current review authorization; this terminal held operation does not resume. This diagnostic performs no mutation or retry. Use existing workflow authorization; do not reset review progress or temporarily retarget, force-push or create a no-op commit merely to refresh metadata.", v.PullNumber, v.ParentPullNumber)
	return &ReviewOperationDiagnostic{explanation, action}
}

// The selected request identity is distinct from a retained mismatched ancestor.
func predecessorParentRecoveryDiagnostic(selected int64, hint *ReviewOperationDiagnostic) *ReviewOperationDiagnostic {
	if hint == nil {
		return nil
	}
	target := "SELECTED_PR"
	if selected > 0 {
		target = fmt.Sprint(selected)
	}
	action := fmt.Sprintf("After the ancestor is aligned, check the selected PR %s again. Any new request requires current review authorization, a fresh key and the current head and configuration. ", target)
	return &ReviewOperationDiagnostic{hint.Explanation, action + hint.NextAction}
}
