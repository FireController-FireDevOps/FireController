package reviews

import (
	"context"
)

var historyPullRecordV4 = historyRecordSpec{
	versions: "review_pull_versions", memberships: "review_pull_memberships", current: "review_current_pulls",
	keys: []string{"number"}, placement: []string{"position"},
	body: []string{"title", "state", "head_sha", "base_ref", "base_sha", "ci_state", "mergeability", "complete", "run_count", "attempt_count", "recent_runs_json", "latest_attempts_json"},
}

var historyPullFactsRecord = func() historyRecordSpec {
	spec := historyPullRecordV4
	spec.body = append(append([]string{}, spec.body...), "metadata_json")
	return spec
}()

// The last slot of an in-memory pull body carries snapshot membership.
var historyPullRecord = func() historyRecordSpec {
	spec := historyPullFactsRecord
	spec.body = append(append([]string{}, spec.body...), "delivery_selected")
	return spec
}()

// Delivery membership comes from the snapshot's immutable order. The
// catalog position remains the cursor position, including gaps left by
// review-only and retired pulls.
const deliveryQueueMembers = `review_queue_snapshots qs
 CROSS JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 CROSS JOIN json_each(qv.queue_json) member`

func deliverySelectedAtRevisionFor(project, pull, revision string) string {
	return `EXISTS(SELECT 1 FROM review_snapshots snapshot
 CROSS JOIN ` + deliveryQueueMembers + `
 WHERE (qs.project_id,qs.snapshot_id)=(snapshot.project_id,snapshot.snapshot_id)
 AND (snapshot.project_id,snapshot.revision)=(` + project + "," + revision + ") AND member.value=" + pull + ")"
}

var deliverySelectedAtRevision = deliverySelectedAtRevisionFor("?1", "?2", "?3")

const deliveryQueueFacts = `(SELECT p.* FROM ` + deliveryQueueMembers + `
 CROSS JOIN review_pulls p ON (p.project_id,p.snapshot_id,p.number)=(qs.project_id,qs.snapshot_id,member.value))`

func requireDeliveryQueue(ctx context.Context, q HistoryQuery, project, snapshot string) error {
	var linked bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_queue_snapshots qs
 JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 WHERE (qs.project_id,qs.snapshot_id)=(?,?))`, project, snapshot).Scan(&linked)
	if err == nil && !linked {
		return historyInconsistent()
	}
	return err
}

var historyRunRecord = historyRecordSpec{
	versions: "review_run_versions", memberships: "review_run_memberships", current: "review_current_runs",
	keys: []string{"id"}, placement: []string{"pull_number", "run_order"},
	body: []string{"pull_number", "source", "source_run_id", "channel", "head_sha", "reviewer", "scope", "outcome", "attributable", "complete", "started_at", "finished_at", "found", "accepted", "routed", "finalized", "fixed", "coverage_limits_json"},
}

var historyAttemptRecordV7 = historyRecordSpec{
	versions: "review_attempt_versions", memberships: "review_attempt_memberships", current: "review_current_attempts",
	keys: []string{"source", "source_attempt_id"}, placement: []string{"pull_number", "position"},
	body: []string{"pull_number", "channel", "head_sha", "state", "started_at", "finished_at", "duration_seconds", "source_run_id", "trigger_id", "provider_review_id"},
}

var historyAttemptRecord = func() historyRecordSpec {
	spec := historyAttemptRecordV7
	spec.body = append(append([]string{}, spec.body...), "reason")
	return spec
}()

var historyRetiredRecord = historyRecordSpec{
	versions: "review_retired_versions", memberships: "review_retired_memberships", current: "review_current_retired",
	keys: []string{"number"}, placement: []string{"position"}, body: []string{"reason", "delivery_owned"},
}
