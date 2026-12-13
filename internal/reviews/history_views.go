package reviews

import (
	"context"
	"strings"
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

const deliverySelectedInView = `EXISTS(
 SELECT 1 FROM ` + deliveryQueueMembers + `
 WHERE (qs.project_id,qs.snapshot_id)=(s.project_id,s.snapshot_id) AND member.value=m.number)`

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

// Current lookup deliberately starts from the selected snapshot and workspace
// before visiting its indexed current references. The historical branch tests
// its snapshot guard before walking any interval history. CROSS JOIN preserves
// that guard-first order even when a project accumulates many old versions.
func historyReadView(name string, spec historyRecordSpec, columns []string) string {
	contains := func(names []string, name string) bool {
		for _, candidate := range names {
			if candidate == name {
				return true
			}
		}
		return false
	}
	selection := func(alias string) string {
		parts := make([]string, 0, len(columns))
		for _, column := range columns {
			expression := "v." + column
			switch column {
			case "project_id", "snapshot_id":
				expression = "s." + column
			case "snapshot_revision":
				expression = "s.revision"
			default:
				if contains(spec.keys, column) || contains(spec.placement, column) {
					expression = alias + "." + column
				}
			}
			parts = append(parts, expression+" AS "+column)
		}
		return strings.Join(parts, ",")
	}
	joins := func(left, right string, columns []string) string {
		parts := []string{left + ".project_id=" + right + ".project_id"}
		for _, column := range columns {
			parts = append(parts, left+"."+column+"="+right+"."+column)
		}
		return strings.Join(parts, " AND ")
	}
	currentKeys := append([]string{}, spec.keys...)
	currentKeys = append(currentKeys, "start_revision")
	currentKeys = append(currentKeys, spec.placement...)
	versionKeys := append([]string{}, spec.keys...)
	versionKeys = append(versionKeys, "version_revision")
	if contains(spec.placement, "pull_number") {
		versionKeys = append(versionKeys, "pull_number")
	}
	return "CREATE VIEW " + name + " AS SELECT " + selection("c") +
		" FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id" +
		" CROSS JOIN " + spec.current + " c ON c.project_id=s.project_id" +
		" CROSS JOIN " + spec.memberships + " m ON " + joins("c", "m", currentKeys) +
		" CROSS JOIN " + spec.versions + " v ON " + joins("m", "v", versionKeys) +
		" UNION ALL SELECT " + selection("m") +
		" FROM review_snapshots s CROSS JOIN " + spec.memberships + " m ON m.project_id=s.project_id AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision)" +
		" CROSS JOIN " + spec.versions + " v ON " + joins("m", "v", versionKeys) +
		" WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id);"
}

const QueuePullsViewSQL = `CREATE VIEW review_queue_pulls AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,CASE WHEN s.revision<=CAST(legacy.value AS INTEGER) THEN c.position ELSE q.key END AS position,c.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_queue_snapshots qs ON qs.project_id=s.project_id AND qs.snapshot_id=s.snapshot_id CROSS JOIN review_queue_versions qv ON qv.project_id=qs.project_id AND qv.id=qs.queue_version CROSS JOIN json_each(qv.queue_json) q LEFT JOIN metadata legacy ON legacy.key='review_queue_membership:legacy_positions:'||s.project_id CROSS JOIN review_current_pulls c ON c.project_id=s.project_id AND c.number=q.value CROSS JOIN review_pull_memberships m ON c.project_id=m.project_id AND c.number=m.number AND c.start_revision=m.start_revision AND c.position=m.position CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,CASE WHEN s.revision<=CAST(legacy.value AS INTEGER) THEN m.position ELSE q.key END AS position,m.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_queue_snapshots qs ON qs.project_id=s.project_id AND qs.snapshot_id=s.snapshot_id CROSS JOIN review_queue_versions qv ON qv.project_id=qs.project_id AND qv.id=qs.queue_version CROSS JOIN json_each(qv.queue_json) q LEFT JOIN metadata legacy ON legacy.key='review_queue_membership:legacy_positions:'||s.project_id CROSS JOIN review_pull_memberships m ON m.project_id=s.project_id AND m.number=q.value AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`

// HistoryReadViewSQL returns independent canonical definitions for startup and
// read-only backup inspection. These are read views, never writable adapters.
func HistoryReadViewSQL() map[string]string {
	result := HistoryReadViewSQLWithDerivedSelectionV17()
	result["review_queue_pulls"] = QueuePullsViewSQL
	return result
}

// HistoryReadViewSQLWithDerivedSelectionV17 preserves the historical derived
// selection view without the current queue-order projection.
func HistoryReadViewSQLWithDerivedSelectionV17() map[string]string {
	result := HistoryReadViewSQLWithStoredSelection()
	result["review_pulls"] = strings.ReplaceAll(result["review_pulls"], "v.delivery_selected", deliverySelectedInView)
	return result
}

func HistoryReadViewSQLWithStoredSelection() map[string]string {
	result := HistoryReadViewSQLV13()
	columns := append([]string{"project_id", "snapshot_id", "position", "number"}, historyPullRecord.body...)
	result["review_pulls"] = historyReadView("review_pulls", historyPullRecord, columns)
	result["review_findings"] = `CREATE VIEW review_findings AS SELECT r.project_id,r.snapshot_id,r.pull_number,r.id AS run_id,f.position,f.source_finding_id,t.title,t.detail,t.severity,f.disposition,f.decision_reason,f.actor,f.decided_at,f.fix_sha,f.proof_note,f.resolved_at,f.route_json,f.operational_proof_json FROM review_runs r JOIN review_finding_versions f ON f.project_id=r.project_id AND f.run_id=r.id AND f.run_version_revision=r.version_revision AND f.pull_number=r.pull_number JOIN review_finding_texts t ON t.project_id=f.project_id AND t.run_id=f.run_id AND t.source_finding_id=f.source_finding_id AND t.text_revision=f.text_revision;`
	return result
}

// HistoryReadViewSQLV13 preserves the copied-text finding view.
func HistoryReadViewSQLV13() map[string]string {
	result := HistoryReadViewSQLV12()
	result["review_findings"] = strings.Replace(result["review_findings"], "f.route_json FROM", "f.route_json,f.operational_proof_json FROM", 1)
	return result
}

func HistoryReadViewSQLV12() map[string]string {
	result := HistoryReadViewSQLV10()
	columns := []string{"project_id", "snapshot_id", "position", "number", "title", "state", "head_sha", "base_ref", "base_sha", "ci_state", "mergeability", "complete", "run_count", "attempt_count", "recent_runs_json", "latest_attempts_json", "metadata_json", "delivery_selected"}
	result["review_pulls"] = historyReadView("review_pulls", historyPullRecord, columns)
	return result
}
func HistoryReadViewSQLV10() map[string]string { return historyReadViewSQL(true, true) }

// HistoryReadViewSQLV6 preserves the exact predecessor backup/startup definition.
func HistoryReadViewSQLV6() map[string]string { return historyReadViewSQL(false, false) }
func HistoryReadViewSQLV7() map[string]string { return historyReadViewSQL(true, false) }
func historyReadViewSQL(metadata, reason bool) map[string]string {
	result :=
		map[string]string{
			"review_pulls":         historyReadView("review_pulls", historyPullRecord, []string{"project_id", "snapshot_id", "position", "number", "title", "state", "head_sha", "base_ref", "base_sha", "ci_state", "mergeability", "complete", "run_count", "attempt_count", "recent_runs_json", "latest_attempts_json"}),
			"review_runs":          historyReadView("review_runs", historyRunRecord, []string{"project_id", "snapshot_id", "pull_number", "run_order", "id", "source", "source_run_id", "channel", "head_sha", "reviewer", "scope", "outcome", "attributable", "complete", "started_at", "finished_at", "found", "accepted", "routed", "finalized", "fixed", "coverage_limits_json", "snapshot_revision", "version_revision"}),
			"review_attempts":      historyReadView("review_attempts", historyAttemptRecord, []string{"project_id", "snapshot_id", "pull_number", "position", "source", "source_attempt_id", "channel", "head_sha", "state", "started_at", "finished_at", "duration_seconds", "source_run_id", "trigger_id", "provider_review_id"}),
			"review_retired_pulls": historyReadView("review_retired_pulls", historyRetiredRecord, []string{"project_id", "snapshot_id", "position", "number", "reason"}),
			"review_findings":      `CREATE VIEW review_findings AS SELECT r.project_id,r.snapshot_id,r.pull_number,r.id AS run_id,f.position,f.source_finding_id,f.title,f.detail,f.severity,f.disposition,f.decision_reason,f.actor,f.decided_at,f.fix_sha,f.proof_note,f.resolved_at,f.route_json FROM review_runs r JOIN review_finding_versions f ON f.project_id=r.project_id AND f.run_id=r.id AND f.run_version_revision=r.version_revision AND f.pull_number=r.pull_number;`,
		}
	if metadata {
		columns := append([]string{"project_id", "snapshot_id", "position", "number"}, historyPullRecord.body[:13]...)
		result["review_pulls"] = historyReadView("review_pulls", historyPullRecord, columns)
	}
	if reason {
		result["review_attempts"] = historyReadView("review_attempts", historyAttemptRecord, []string{"project_id", "snapshot_id", "pull_number", "position", "source", "source_attempt_id", "channel", "head_sha", "state", "started_at", "finished_at", "duration_seconds", "source_run_id", "trigger_id", "provider_review_id", "reason"})
	}
	return result
}
