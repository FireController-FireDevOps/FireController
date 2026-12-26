package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

// normalStopReasons are held or failed review stops that are ordinary waits
// or outcomes of the PR's own state: provider limits and cooldowns, waiting
// on a parent or predecessor, a newer push or configuration, findings to fix,
// CI that is red, a lane closed or out of rounds on purpose, or a stop
// already alerted another way. Instance health
// treats every other stop that stays the newest for its PR lane as a
// controller fault, so a new reason alerts until it is listed here.
var normalStopReasons = []string{
	"allowance_exhausted", HostedReplyWaitReason, hostedCaptureAttentionHold,
	"source_rate_limited",
	"preparation_source_refresh_provider_rate_limited", "preparation_source_resolution_provider_rate_limited",
	"routed_findings_pending", "review_evidence_pending", "source_obligations_pending", "source_not_finalized",
	"predecessor_unfinished", "predecessor_parent_moved", "predecessor_identity_changed", "predecessor_unavailable",
	"parent_moved", "parent_unavailable", "parent_identity_changed", "parent_ambiguous",
	"target_changed", "source_changed", "comparison_changed", "repository_changed", "default_base_changed",
	"hosted_continuation_changed", "hosted_continuation_superseded", "target_already_covered", "cli_partial_comparison_already_reviewed",
	"project_file_limit", "provider_review_active", "preparation_duplicate",
	"execution_binding_changed", "configuration_changed", "policy_changed", "capability_changed", "requester_revoked",
	"pull_draft", "private_unqualified", "cancelled", "ci_required_checks_failed", "ci_required_check_missing", "ci_merge_pending",
	"restore_reconciled", "synthetic_stop", "synthetic_isolation_hold", "fixture_stop",
	// Deliberate stops: a lane closed on purpose (owners close lanes on
	// slices behind the lane's next PR), rounds used up or full, and the other outcomes the
	// stopped-request notices also treat as quiet (stopped_notifications.go).
	"review_round_closed", "review_round_complete", "review_round_capacity", "review_round_changed",
	cliDraftWait, "cli_partial_settled", "target_merged", "target_closed", HostedSupersededReason, HostedComparisonChangedReason,
}

// CLITimeLimitReason marks a CLI review stopped because it was still running
// when its time (settings.review.dispatch_seconds) ran out.
const CLITimeLimitReason = "cli_time_limit"

// FaultStopSQL matches a held or failed operation, aliased o, whose stop is
// not a normal wait. A reply-pending hold whose wait chain ended without a
// replacement is an owned condition instead (BlockedPulls), not a fault. A
// stop still on a retry schedule is waiting, not stuck: it alerts once that
// schedule has run out.
func FaultStopSQL(o string) string {
	// A transient hold still on its retry schedule is waiting, not stuck.
	retrying := unusedRetrySQL(o, o+".reason") + ` AND ` + unusedRetryCountSQL(o) + `<` + strconv.Itoa(len(unusedPreparationRetrySchedule))
	faultRetrying := faultRetryableSQL(o) + ` AND ` + faultRetryCountSQL(o) + `<=` + strconv.Itoa(len(unusedPreparationRetrySchedule))
	return `(` + faultStateSQL(o) + ` AND NOT (` + retrying + `) AND NOT (` + faultRetrying + `))`
}

func unusedRetryCountSQL(o string) string {
	return `(SELECT count(*) FROM review_execution_attempts old
 JOIN review_execution_transitions t ON t.attempt_id=old.id AND t.revision=2 WHERE old.operation_id=` + o + `.id AND old.id<>` + o + `.attempt_id
 AND ` + unusedRetrySQL(o, "t.reason") + `)`
}

// faultStateSQL matches a held or failed operation, or one a restart cancelled,
// aliased o, whose stop is not a normal wait and whose lane is still open.
func faultStateSQL(o string) string {
	quoted := make([]string, len(normalStopReasons))
	for i, reason := range normalStopReasons {
		quoted[i] = "'" + reason + "'"
	}
	// A lane its owner has closed expects no more reviews, so its last stop
	// waits on nobody; the same deliberate close normalStopReasons lists, seen
	// after the stop (11 Dec 2026, #140 closed while preparing).
	closedLane := `EXISTS(SELECT 1 FROM review_round_controls rc WHERE rc.project_id=` + o + `.project_id AND rc.pull_number=` + o + `.pull_number AND rc.channel=` + o + `.channel AND rc.closed=1)`
	// A restart while a review was being prepared cancels the attempt before
	// anything was asked of the provider. Nobody asked for that stop, so it is
	// a fault too; every other cancellation is somebody's decision.
	return `(` + o + `.state IN ('held','failed') AND ` + o + `.reason NOT IN (` + strings.Join(quoted, ",") + `)
 OR ` + o + `.state='cancelled' AND ` + o + `.reason IN ('supervisor_stopping','supervisor_interrupted')) AND NOT ` + closedLane
}

// faultRetryableSQL matches a fault stop, aliased o, that no dedicated retry
// or hold owns: a restart cutting off a running review, an unexpected
// provider or capture failure, any new reason nobody has classified yet.
// None is proven permanent, so automatic scheduling retries each on
// unusedPreparationRetrySchedule (faultRetryDue) before it alerts. Before
// this a stop like that left the lane on "Tried this commit" until someone
// noticed (21 Dec 2026: a deploy cut off FireController #225's CLI review).
// An unread Hosted review keeps its lane hold (fc-hosted-unread-import-hold).
// A review that ran out of time would most likely do so again, at the cost of
// another allowance, so it alerts and waits for a new commit or a request.
func faultRetryableSQL(o string) string {
	return `(` + faultStateSQL(o) + ` AND NOT (` + unusedRetrySQL(o, o+".reason") + `) AND ` + o + `.reason NOT IN ('` + hostedChatGateHold + `','` + CLITimeLimitReason + `')
 AND NOT (` + hostedUnreadUndecidedFor(o) + `))`
}

// faultRetryCountSQL counts the retryable fault stops on operation o's PR,
// lane and head, o included. A new push starts the count again.
func faultRetryCountSQL(o string) string {
	f := o + "_fr"
	return `(SELECT count(*) FROM review_operations ` + f + ` WHERE ` + f + `.project_id=` + o + `.project_id AND ` + f + `.pull_number=` + o + `.pull_number
 AND ` + f + `.channel=` + o + `.channel AND ` + f + `.head_sha=` + o + `.head_sha AND ` + faultRetryableSQL(f) + `)`
}

// FaultRetryOverdueSQL matches a retryable fault stop, aliased o, whose next
// automatic retry should have run before the one time parameter: automatic
// scheduling is off for the lane, or the retry itself is stuck. It alerts like
// any fault stop instead of waiting on a retry that will not come.
func FaultRetryOverdueSQL(o string) string {
	return `(` + faultRetryableSQL(o) + ` AND ` + retryOverdueSQL(o, faultRetryCountSQL(o)) + `)`
}

// PreparationRetryOverdueSQL is for transient stops retried on the same
// operation. Only count a missed retry for automatic work still enabled on
// its original configuration. A manual stop waits for the person who asked.
func PreparationRetryOverdueSQL(o string) string {
	return `(` + o + `.state='held' AND ` + unusedRetrySQL(o, o+".reason") + ` AND ` + faultStateSQL(o) + `
 AND EXISTS(SELECT 1 FROM review_selections s
 JOIN review_automatic_selections a ON a.project_id=s.project_id AND a.selection_id=s.id
 JOIN review_scheduling r ON r.project_id=s.project_id
 JOIN review_execution_config cfg ON cfg.project_id=s.project_id AND cfg.revision=s.configuration_revision
 WHERE s.operation_id=` + o + `.id AND s.project_id=` + o + `.project_id AND a.pull_number=` + o + `.pull_number
 AND CASE s.channel WHEN 'cli' THEN r.automatic_cli ELSE r.automatic_hosted END
 AND cfg.revision=(SELECT max(revision) FROM review_execution_config WHERE project_id=s.project_id)
 AND json_extract(cfg.body_json,'$.paused')=0
 AND NOT EXISTS(SELECT 1 FROM review_pull_scheduling p WHERE p.project_id=s.project_id AND p.pull_number=a.pull_number AND p.paused))
 AND ` + retryOverdueSQL(o, "1+"+unusedRetryCountSQL(o)) + `)`
}

func retryOverdueSQL(o, ordinal string) string {
	var delays strings.Builder
	for i, delay := range unusedPreparationRetrySchedule {
		delays.WriteString(" WHEN " + strconv.Itoa(i+1) + " THEN " + strconv.FormatFloat(delay.Seconds(), 'f', -1, 64))
	}
	return `coalesce(julianday(` + o + `.updated_at)+(CASE ` + ordinal + delays.String() + ` END)/86400.0<julianday(?),0)`
}

// PreparationRetryExpected checks live holds in the health read transaction
// after the retry deadline. Only accept planner waits seen during the
// grace period: an old busy lane does not prove a continuing wait.
func PreparationRetryExpected(ctx context.Context, tx *sql.Tx, project, channel, id string, now, since time.Time) (bool, error) {
	var provider, account string
	err := tx.QueryRowContext(ctx, `SELECT a.provider,a.account FROM review_operations o
 JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.operation_id=o.id
 JOIN review_current_pulls c ON c.project_id=o.project_id AND c.number=o.pull_number
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE o.id=? AND o.project_id=? AND o.channel=? AND v.state='open' AND v.head_sha=o.head_sha
 AND NOT EXISTS(SELECT 1 FROM review_operation_waits WHERE operation_id=o.id)
 AND coalesce((SELECT json_extract(d.body,'$.reason') FROM review_selection_decision_history d
 WHERE d.project_id=o.project_id AND d.channel=o.channel AND d.phase='automatic_plan' AND julianday(d.last_seen_at)>=max(julianday(o.updated_at),julianday(?))
 ORDER BY sequence DESC LIMIT 1),'') NOT IN ('provider_restore_hold','source_credential_wait','provider_account_wait','provider_lane_busy','lane_busy')`, id, project, channel, since.UTC().Format(time.RFC3339Nano)).Scan(&provider, &account)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := requireReviewDispatch(ctx, tx, project, channel); dispatchHeld(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if channel == "hosted" {
		until, _, err := hostedCooldownUntil(ctx, tx, project, provider, account, now)
		return until.IsZero(), err
	}
	return true, nil
}
