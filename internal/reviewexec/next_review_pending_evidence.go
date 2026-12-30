package reviewexec

import "context"

// Only inspect pending proofs for this PR and channel, never provider captures or a
// recent-history window. Missing adjudication (including a missing capture)
// and non-boolean finalization cannot establish a fixes-only obligation.
const pendingFixesSQL = `SELECT count(*) > 0 AND
 coalesce(min(coalesce(json_type(` + adjudicationJSON + `,'$.finalized')='true',0)),0)
 FROM review_comparison_proofs p
 LEFT JOIN review_adjudication_state s ON s.evidence_id=p.evidence_id AND s.project_id=p.project_id
 WHERE p.project_id=? AND p.pull_number=? AND p.channel=? AND p.state='pending'`

// pendingReviewFixes specializes read-only PR and next-review explanations. The v2
// ledger validates coverageProof on every source mutation: a finalized pending
// proof can only be waiting for accepted fixes. Mixed/unfinalized obligations
// retain the scheduler's generic reason. This is not an admission decision.
func pendingReviewFixes(ctx context.Context, q EvidenceQuery, project string, pull int64, channel string) (bool, error) {
	var fixesPending bool
	err := q.QueryRowContext(ctx, pendingFixesSQL, project, pull, channel).Scan(&fixesPending)
	return fixesPending, err
}

// This source-only projection is independent of round reservation/credit. A
// failed or cancelled partial capture can have work without occupying a round.
func retainedCLIObligations(ctx context.Context, q EvidenceQuery, project string, pull int64) (undecided, fixes bool, err error) {
	const decisions = ` AND json_array_length(` + evidenceJSON + `,'$.capture.review.Findings')>0 AND (
 NOT EXISTS(SELECT 1 FROM review_adjudication_state s WHERE s.project_id=e.project_id AND s.evidence_id=e.id)
 OR EXISTS(SELECT 1 FROM review_adjudication_state s, json_each(` + adjudicationJSON + `,'$.findings') f
 WHERE s.project_id=e.project_id AND s.evidence_id=e.id AND json_extract(f.value,'$.disposition')='unadjudicated'))`
	const accepted = ` AND EXISTS(SELECT 1 FROM review_adjudication_state s, json_each(` + adjudicationJSON + `,'$.findings') f
 WHERE s.project_id=e.project_id AND s.evidence_id=e.id AND ` + partialAcceptedFixPending + `)`
	err = q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+retainedCLIResults+decisions+"), EXISTS(SELECT 1"+retainedCLIResults+accepted+")", project, pull, project, pull).Scan(&undecided, &fixes)
	return
}
