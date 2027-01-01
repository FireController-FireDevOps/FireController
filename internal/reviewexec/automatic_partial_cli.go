package reviewexec

import (
	"context"
)

const partialCLIResults = ` FROM review_operations o
 CROSS JOIN review_execution_evidence e ON e.project_id=o.project_id AND e.attempt_id=o.attempt_id AND e.operation_id=o.id
 WHERE o.project_id=? AND o.pull_number=? AND o.channel='cli' AND o.state='failed'
 AND json_extract(e.body_json,'$.capture.review.Complete')=0`

// undecidedPartialCLI finds saved findings of an unfinished CLI review that
// nobody has decided, or that were accepted and not fixed yet.
const undecidedPartialCLI = `SELECT EXISTS(SELECT 1 FROM review_operations o
 CROSS JOIN review_execution_evidence e ON e.project_id=o.project_id AND e.attempt_id=o.attempt_id AND e.operation_id=o.id
 WHERE o.project_id=? AND o.pull_number=? AND o.channel='cli' AND o.state IN ('failed','cancelled','rate_limited')
 AND json_extract(e.body_json,'$.capture.review.Complete')=0
 AND json_array_length(e.body_json,'$.capture.review.Findings')>0
 AND (NOT EXISTS(SELECT 1 FROM review_adjudication_state s WHERE s.project_id=e.project_id AND s.evidence_id=e.id)
 OR EXISTS(SELECT 1 FROM review_adjudication_state s, json_each(s.body_json,'$.findings') f
 WHERE s.project_id=e.project_id AND s.evidence_id=e.id
 AND (json_extract(f.value,'$.disposition')='unadjudicated' OR json_extract(f.value,'$.disposition')='accepted'
 AND json_extract(f.value,'$.fix_sha')='' AND json_type(f.value,'$.operational_proof') IS NOT 'object'))))`

func partialCLIComparisonExists(ctx context.Context, q EvidenceQuery, project string, repo, number int64, head, base, ref, parent string, parentNumber int64) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+partialCLIResults+`
 AND (o.reason IN('coverage_incomplete','coverage_partial','cli_partial_settled') OR json_array_length(e.body_json,'$.capture.review.Findings')>0
 OR (o.reason='capture_retained' AND json_extract(e.body_json,'$.capture.review.Outcome')='failed'
 AND json_extract(e.body_json,'$.capture.review.coverage_limits[0]')=?))
 AND o.head_sha=? AND json_extract(e.body_json,'$.anchor.repository_id')=?
 AND json_extract(e.body_json,'$.anchor.base_sha')=? AND json_extract(e.body_json,'$.anchor.base_ref')=?
 AND json_extract(e.body_json,'$.anchor.parent_sha')=? AND json_extract(e.body_json,'$.anchor.parent_pull_number')=?)`,
		project, number, "CodeRabbit reported unreviewed files.", head, repo, base, ref, parent, parentNumber).Scan(&exists)
	return exists, err
}
