package publicview

import "strings"

// A rule says what happens to one field of an answer before a visitor gets it.
// Any other value names the shape of the object, or list of objects, inside.
const (
	show  = "show"  // sent as it is
	blank = "blank" // private, but the page needs the field: sent empty
	omit  = "omit"  // private: left out
	slug  = "slug"  // the project's private ID, sent as its public address
	alias = "alias" // a private ID, sent as one that can't be traced back
	page  = "page"  // a paging cursor, sent sealed
)

func inside(shape string) string { return "@" + shape }

func shapeName(rule string) (string, bool) { return strings.CutPrefix(rule, "@") }

// fields decides, for every field the service can send in these answers,
// whether a visitor may see it. A field without a rule is never sent, and
// TestEveryFieldHasARule fails until someone adds one. Before choosing "show",
// ask whether a stranger may read whatever an agent or a person could put there.
var fields = map[string]map[string]string{
	"ProjectMapOverview": {
		"project_id": slug, "goal": inside("ProjectMapEntry"), "areas": inside("ProjectMapEntry"), "pieces": inside("ProjectMapEntry"),
		"updated_at": show, "active_jobs": show, "pulls": inside("ProjectPulls"),
	},
	// Only entries placed on the Project page get here.
	"ProjectMapEntry": {
		"id": alias, "project_id": slug, "kind": show, "placement": show, "title": show, "description": show, "state": show, "next": show,
		"phases": inside("ProjectMapPhase"), "links": inside("ProjectMapLink"), "archived": show, "updated_at": show,
		"revision": blank, "where": blank, "trigger": blank, "created_at": blank, "position": omit,
	},
	"ProjectMapPhase": {"id": blank, "name": show, "state": show, "archived": show},
	"ProjectMapLink":  {"label": show, "url": show},
	"ProjectPulls":    {"open": show, "merged": show, "merged_30_days": show, "first_merge_at": show, "weeks": inside("ProjectPullWeek"), "counted_at": show},
	"ProjectPullWeek": {"monday": show, "merged": show},

	"JobSummary": {
		"id": alias, "title": show, "worker_id": alias, "status": show, "work": inside("JobWork"),
		"revision": blank, "progress_summary": blank, "blocker": blank, "progress_truncated": blank, "blocker_truncated": blank,
		"closed_as": omit, "drop_reason": omit,
	},
	"JobWork":    {"last_moved_at": show, "state": blank, "reason": blank, "approved_work": blank, "approved_by": blank},
	"JobChanges": {"project_id": slug, "days": show, "items": inside("JobChange"), "truncated": show},
	"JobChange":  {"job_id": alias, "title": show, "body": show, "at": show, "at_is_latest_possible_start": show, "size": show},

	"Worker":      {"id": alias, "project_id": slug, "name": show, "retired": omit, "management": omit, "worker_type": omit},
	"ProjectRole": {"role": show, "worker_id": alias, "state": show, "revision": blank, "updated_at": omit},

	"ReviewQueue": {
		"project_id": slug, "configured": show, "revision": show, "snapshot_id": show, "source": show, "observed_at": show, "recorded_at": show,
		"items": inside("ReviewPullSummary"), "head_position": show, "cursor": page, "has_more": show,
		"observer": omit,
	},
	"ReviewPull": {
		"project_id": slug, "revision": show, "snapshot_id": show, "source": show, "observed_at": show, "recorded_at": show,
		"pull": inside("ReviewPullSummary"),
	},
	"ReviewRuns": {
		"project_id": slug, "revision": show, "snapshot_id": show, "source": show, "observed_at": show, "recorded_at": show,
		"items": inside("ReviewRunSummary"), "cursor": page, "has_more": show,
	},
	"ReviewRunDetail": {
		"project_id": slug, "revision": show, "snapshot_id": show, "source": show, "observed_at": show, "recorded_at": show,
		"pull_number": show, "run": inside("ReviewRunSummary"), "findings": inside("ReviewFinding"), "cursor": page,
		"started_ahead_of": show, "round": show,
	},
	"ReviewPullSummary": {
		"number": show, "title": show, "state": show, "is_draft": show, "merged_at": show, "closed_at": show,
		"head_sha": show, "base_ref": show, "base_sha": show, "diff": inside("ReviewPullDiff"),
		"ci_state": show, "mergeability": show, "merge_status": inside("ReviewMergeStatus"), "observation": inside("ReviewPullObservationHealth"),
		"priority": show, "priority_promoted": show, "queue_position": show,
		"parent_pull_number": show, "parent_base_moved": show, "long_lived_base": show, "stack_waits": inside("ReviewPullStackWait"),
		"levelled_off": inside("ReviewLevelledOffChannels"), "review_size": inside("ReviewSize"),
		"complete": show, "run_count": show, "run_counts": inside("ReviewRunCounts"), "attempt_count": show,
		"recent_runs": inside("ReviewRunSummary"), "latest_attempts": inside("ReviewAttemptSummary"),
	},
	"ReviewPullDiff":            {"files": show, "additions": show, "deletions": show},
	"ReviewPullStackWait":       {"channel": show, "pull_number": show, "reason": show},
	"ReviewLevelledOffChannels": {"hosted": inside("ReviewLevelledOff"), "cli": inside("ReviewLevelledOff")},
	"ReviewLevelledOff":         {"rounds": show, "average_score": show},
	"ReviewSize": {
		"pull_number": show, "suggested_max_pr_files": show, "max_review_files": show, "files": show, "remaining_files": show,
		"excess_files": show, "completed_reviews": show, "retained_reviews": show, "above_suggested": show, "unavailable": show, "message": show,
	},
	"ReviewMergeStatus": {"state": show, "reason": show, "auto_merge": inside("ReviewAutoMerge"), "unavailable_action": omit, "merge_request": omit},
	"ReviewAutoMerge":   {"method": show, "enabled_at": show, "enabled_by": blank},
	"ReviewPullObservationHealth": {
		"state": show, "checked_at": show, "last_success_at": show, "ci_checked_at": show, "ci_gate_state": show, "ci_gate_ref": show,
		"ci_required_checks": show, "ci_failed_checks": show, "ci_timing": inside("ReviewCITiming"), "ci_review_check": show, "hosted_checked_at": show,
		"next_check_at": omit, "error": omit, "ci_error": omit, "hosted_error": omit,
	},
	"ReviewCITiming":  {"queued_at": show, "started_at": show, "typical_seconds": show},
	"ReviewRunCounts": {"hosted": show, "cli": show, "subagent": show, "manual": show},
	"ReviewRunSummary": {
		"id": show, "pull_number": show, "channel": show, "head_sha": show, "outcome": show, "source": show, "source_run_id": alias,
		"attributable": show, "complete": show, "finalized": show, "missing_findings": show, "files": show, "lines": inside("ReviewRunLines"),
		"started_at": show, "finished_at": show, "display_start_at": show, "display_request_at": show,
		"found": show, "accepted": show, "routed": show, "fixed": show, "retained_undecided": show,
		"current_accepted": show, "current_pending_fixes": show, "current_routed": show,
		"accepted_severity": inside("ReviewAcceptedSeverity"), "current_accepted_severity": inside("ReviewAcceptedSeverity"),
		// People and agents write these three by hand.
		"reviewer": blank, "scope": blank, "coverage_limits": blank,
	},
	"ReviewRunLines":         {"additions": show, "deletions": show},
	"ReviewAcceptedSeverity": {"major": show, "minor": show, "trivial": show, "unknown": show, "complete": show},
	"ReviewAttemptSummary": {
		"source_attempt_id": alias, "channel": show, "head_sha": show, "state": show, "started_at": show, "finished_at": show,
		"duration_seconds": show, "source_run_id": alias, "trigger_id": blank, "provider_review_id": blank, "reason": omit,
	},
	"ReviewFinding": {
		"source_finding_id": alias, "title": show, "detail": show, "severity": show, "display_severity": show, "original_severity": show, "severity_reason": omit, "disposition": show,
		"fix_sha": show, "resolved_at": show, "decided_at": blank,
		"decision_reason": blank, "actor": blank, "proof_note": blank, "operational_proof": omit, "route": omit,
	},

	"ReviewProgress": {
		"project_id": slug, "evaluated_at": show, "items": inside("ReviewProgressItem"),
		"hosted_lane_hold": omit, "hosted_cooldown_until": omit, "hosted_cooldown_chat_limit": omit,
	},
	"ReviewProgressItem": {"pull_number": show, "channels": inside("ReviewRoundProgress"), "unreadable": show, "subagent_pending": omit, "incoming_routes_pending": omit, "full_ci_stack_wait": show},
	"ReviewRoundProgress": {
		"channel": show, "configured": show, "revision": show, "epoch": show, "closed": show, "minimum": show, "maximum": show,
		"maximum_unbounded": show, "taper": show, "used": show, "dry": show, "tapered": show, "pending": show, "pending_execution": show,
		"pending_adjudication": show, "retained_adjudication_pending": show, "fixes_pending": show, "queue": inside("ReviewQueuedPosition"),
		"queued_since": show,
		"place":        show, "place_behind": show,
		"submission_evidence": omit, "activity_evidence": omit, "abandoned_hosted_activity": omit, "cancelled_wait": omit, "wait": omit,
		"wait_chat_limit": omit, "source_retry": omit, "reply_wait": omit, "unread_reviews": omit, "deployment_draining": omit,
	},
	"ReviewQueuedPosition": {"ahead": show, "holding": show, "more": show, "ahead_count": show},
}
