package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func validCoverageSource(current SourcePlan) bool {
	observed, err := time.Parse(time.RFC3339Nano, current.ObservedAt)
	return err == nil && !observed.IsZero() && current.SourceReason == "" && current.Repository.ID > 0 && repository.MatchString(current.Repository.FullName) && current.Repository.DefaultBranch != "" && safeText(current.Repository.DefaultBranch, 256) &&
		sameTarget(current.Pull, current.Repository.ID, current.Pull.Number) && current.Pull.Number > 0 && current.Pull.Number <= 2147483647 && current.Pull.State == "open" && !current.Pull.Merged && current.Pull.ChangedFiles > 0 &&
		current.Pull.BaseRef != "" && safeText(current.Pull.BaseRef, 256) && sha.MatchString(current.ParentSHA) && current.ParentSHA == current.Pull.BaseSHA && current.ParentPullNumber >= 0 && current.ParentPullNumber <= 2147483647 && current.ParentPullNumber != current.Pull.Number &&
		(current.ParentPullNumber != 0 || current.Pull.BaseRef == current.Repository.DefaultBranch)
}

// ComparisonState separates completed PR/channel review progress from unresolved
// native evidence on any head. Covered does not claim that later code was reviewed;
// Pending dominates admission even when a prior review is complete.
type ComparisonState struct {
	Covered          bool
	Pending          bool
	ExternalPending  bool
	CaptureAttention bool
	RoundsConfigured bool
	RoundsComplete   bool
}

// Coverage reports completed PR/channel review progress only when no native
// operation in the selected channel on this PR still needs capture, adjudication,
// finalization or proof.
func (e *Engine) Coverage(ctx context.Context, project string, current SourcePlan, channel string) (bool, error) {
	state, err := e.Comparison(ctx, project, current, channel)
	return state.Covered && !state.Pending, err
}

// Comparison reads indexed native proof facts without provider work.
// Callers supply selected PR identity; imported browser history is not credit.
// Source freshness is an admission guard, not a reset of completed review progress.
func (e *Engine) Comparison(ctx context.Context, project string, current SourcePlan, channel string) (ComparisonState, error) {
	if channel != "cli" && channel != "hosted" || !identifier.MatchString(project) || !validCoverageSource(current) {
		return ComparisonState{}, invalid()
	}
	var result ComparisonState
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := requireSourceObligationsClear(ctx, tx, project, current.Pull.Number); err != nil {
			return err
		}
		var repositoryID int64
		if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, project).Scan(&repositoryID); err != nil {
			return err
		}
		if repositoryID != current.Repository.ID {
			return sourceHold("repository_changed")
		}
		var err error
		result, err = e.nextReviewProgress(ctx, tx, project, repositoryID, current.Pull.Number, channel)
		return err
	})
	if err != nil {
		return ComparisonState{}, err
	}
	return result, nil
}

// Queries read saved results as an empty object when their JSON is damaged, so
// one such row cannot fail the query for its whole PR.
const (
	evidenceJSON     = `CASE WHEN json_valid(e.body_json) THEN e.body_json ELSE '{}' END`
	adjudicationJSON = `CASE WHEN json_valid(s.body_json) THEN s.body_json ELSE '{}' END`
)

// Retained partial findings are obligations even after execution releases its
// reservation. Use existing operation/evidence indexes, independently of the
// completed-round proof ledger and the currently published browser snapshot.
const partialCLIResults = ` FROM review_operations o
 CROSS JOIN review_execution_evidence e ON e.project_id=o.project_id AND e.attempt_id=o.attempt_id AND e.operation_id=o.id
 WHERE o.project_id=? AND o.pull_number=? AND o.channel='cli' AND o.state='failed'
 AND json_extract(` + evidenceJSON + `,'$.capture.review.Complete')=0`

// Findings survive every known terminal CLI process outcome. Keep the narrower
// failed-only comparison suppression separate from these durable obligations.
const retainedCLIResults = ` FROM review_operations o
 CROSS JOIN review_execution_evidence e ON e.project_id=o.project_id AND e.attempt_id=o.attempt_id AND e.operation_id=o.id
 WHERE o.project_id=? AND o.pull_number=? AND o.channel='cli' AND o.state IN ('failed','cancelled','rate_limited')
 AND json_extract(` + evidenceJSON + `,'$.capture.review.Complete')=0`

const partialAcceptedFixPending = `json_extract(f.value,'$.disposition')='accepted'
 AND json_extract(f.value,'$.fix_sha')='' AND json_type(f.value,'$.operational_proof') IS NOT 'object'`

const partialCLIPending = ` AND json_array_length(` + evidenceJSON + `,'$.capture.review.Findings')>0
 AND (NOT EXISTS(SELECT 1 FROM review_adjudication_state s WHERE s.project_id=e.project_id AND s.evidence_id=e.id)
 OR EXISTS(SELECT 1 FROM review_adjudication_state s, json_each(` + adjudicationJSON + `,'$.findings') f
 WHERE s.project_id=e.project_id AND s.evidence_id=e.id
 AND (json_extract(f.value,'$.disposition')='unadjudicated' OR (` + partialAcceptedFixPending + `))))`

// unreadablePartialCLI finds what the empty object above stands for.
const unreadablePartialCLI = ` FROM review_operations o
 CROSS JOIN review_execution_evidence e ON e.project_id=o.project_id AND e.attempt_id=o.attempt_id AND e.operation_id=o.id
 LEFT JOIN review_adjudication_state s ON s.project_id=e.project_id AND s.evidence_id=e.id
 WHERE o.project_id=? AND o.pull_number=? AND o.channel='cli' AND o.state IN ('failed','cancelled','rate_limited')
 AND (CASE WHEN json_valid(e.body_json) THEN json_type(e.body_json,'$.capture.review') IS NOT 'object' ELSE 1 END
 OR s.evidence_id IS NOT NULL AND CASE WHEN json_valid(s.body_json) THEN json_type(s.body_json,'$.findings') IS NULL ELSE 1 END)`

// Compare the admitted Git identities. A change in scheduling or adjudication
// alone must not spend another automatic CLI run on the same partial input.
func partialCLIComparisonExists(ctx context.Context, q EvidenceQuery, project string, repo, number int64, head, base, ref, parent string, parentNumber int64) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+partialCLIResults+`
 AND (o.reason IN('coverage_incomplete','coverage_partial','cli_partial_settled') OR json_array_length(`+evidenceJSON+`,'$.capture.review.Findings')>0
 OR (o.reason='capture_retained' AND json_extract(`+evidenceJSON+`,'$.capture.review.Outcome')='failed'
 AND json_extract(`+evidenceJSON+`,'$.capture.review.coverage_limits[0]') IN (?,?)))
 AND o.head_sha=? AND json_extract(`+evidenceJSON+`,'$.anchor.repository_id')=?
 AND json_extract(`+evidenceJSON+`,'$.anchor.base_sha')=? AND json_extract(`+evidenceJSON+`,'$.anchor.base_ref')=?
 AND json_extract(`+evidenceJSON+`,'$.anchor.parent_sha')=? AND json_extract(`+evidenceJSON+`,'$.anchor.parent_pull_number')=?)`,
		project, number, reviewprovider.CLIUnreviewedFilesLimit, reviewprovider.CLIUnverifiedFindingsLimit, head, repo, base, ref, parent, parentNumber).Scan(&exists)
	return exists, err
}

const (
	comparisonDirtyExists   = `EXISTS(SELECT 1 FROM review_comparison_proofs WHERE project_id=? AND pull_number=? AND channel=? AND state='dirty')`
	comparisonPendingExists = `EXISTS(SELECT 1 FROM review_comparison_proofs WHERE project_id=? AND pull_number=? AND channel=? AND state='pending')`
	comparisonReadyExists   = `EXISTS(SELECT 1 FROM review_comparison_proofs WHERE project_id=? AND pull_number=? AND channel=? AND state='ready' AND repository_id=?)`
)

// channelProgress reads completed native PR/channel outcomes. Captured anchors
// remain evidence provenance; later commits cannot reopen earned progress.
// Pending obligations still apply across every retained head. An earlier result
// that cannot be read refuses the lane until a newer full review replaces it.
func channelProgress(ctx context.Context, tx *sql.Tx, project string, repositoryID, number int64, channel string) (ComparisonState, error) {
	result, lost, err := owedReviewProgress(ctx, tx, project, repositoryID, number, channel)
	if err != nil {
		return ComparisonState{}, err
	}
	for _, operation := range lost {
		replaced, err := lostResultReplaced(ctx, tx, project, repositoryID, operation)
		if err != nil {
			return ComparisonState{}, err
		}
		if replaced {
			continue
		}
		// A finished review whose result was never saved is owed, not damaged.
		if proof, err := deriveComparisonProof(ctx, tx, project, operation); err == nil && proof.evidence == "" {
			result.Pending = true
			continue
		} else if err != nil && !storedRecordRefused(err) {
			return ComparisonState{}, err
		}
		return ComparisonState{}, &automaticProjectStateError{adjudicationStorageError()}
	}
	return result, nil
}

// lostResultReplaced reports whether a newer review of the same lane found
// again whatever an unreadable one had found. FireController always asks for
// the whole PR ("full review", or the CLI's comparison with the base), so any
// newer finished review with decided findings qualifies, unless it says that it
// left something out.
func lostResultReplaced(ctx context.Context, q EvidenceQuery, project string, repositoryID int64, operation string) (bool, error) {
	var replaced bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations lost
 JOIN review_comparison_proofs p ON p.project_id=lost.project_id AND p.pull_number=lost.pull_number AND p.channel=lost.channel
 JOIN review_operations newer ON newer.id=p.operation_id
 JOIN review_execution_evidence e ON e.id=p.evidence_id
 WHERE lost.project_id=? AND lost.id=? AND p.state='ready' AND p.repository_id=? AND newer.id<>lost.id
 AND julianday(lost.created_at) IS NOT NULL AND rtrim(newer.created_at,'Z')>rtrim(lost.created_at,'Z')
 AND COALESCE(json_array_length(`+evidenceJSON+`,'$.capture.review.coverage_limits'),0)=0)`, project, operation, repositoryID).Scan(&replaced)
	return replaced, err
}

// nextReviewProgress is channelProgress for starting another review, and
// reports what it could not read.
func (e *Engine) nextReviewProgress(ctx context.Context, tx *sql.Tx, project string, repositoryID, number int64, channel string) (ComparisonState, error) {
	result, lost, err := owedReviewProgress(ctx, tx, project, repositoryID, number, channel)
	if len(lost) > 0 {
		e.noteUnreadable(project, number, lost[0], &unreadableResult{adjudicationStorageError()})
	}
	return result, err
}

// owedReviewProgress reads whether a lane still owes its PR a review. Earlier
// results that cannot be read, returned as lost requests, never stop the next
// one: at worst one comparison is reviewed twice, and each counts as a used
// round. Whatever decides that a PR has passed uses channelProgress.
func owedReviewProgress(ctx context.Context, tx *sql.Tx, project string, repositoryID, number int64, channel string) (result ComparisonState, lost []string, err error) {
	result, retained, err := retainedChannelProgress(ctx, tx, project, repositoryID, number, channel)
	if err != nil {
		return ComparisonState{}, nil, err
	}
	if !retained.unreadable && !retained.pending {
		return result, nil, nil
	}
	lost, readable, err := unreadableResults(ctx, tx, project, number, channel)
	if err != nil {
		return ComparisonState{}, nil, err
	}
	if !readable {
		result.Pending = result.ExternalPending || result.CaptureAttention || retained.partial
	}
	if len(lost) == 0 || !result.RoundsConfigured || result.RoundsComplete {
		return result, lost, nil
	}
	c, err := readRoundRecord(ctx, tx, project, number, channel)
	if err != nil {
		return ComparisonState{}, nil, err
	}
	_, used, err := roundUnfinalizedResults(ctx, tx, c, "")
	if err != nil {
		return ComparisonState{}, nil, err
	}
	result.RoundsComplete = !c.MaximumUnbounded && c.Used+used >= c.Maximum
	return result, lost, nil
}

// unreadableResults lists the lane's requests whose result is missing or
// cannot be read, and reports whether an unfinished one can still be decided.
func unreadableResults(ctx context.Context, tx *sql.Tx, project string, number int64, channel string) (lost []string, readable bool, err error) {
	query, args := `SELECT operation_id,state FROM review_comparison_proofs WHERE project_id=? AND pull_number=? AND channel=? AND state IN ('dirty','pending')`, []any{project, number, channel}
	if channel == "cli" {
		query += " UNION SELECT o.id,'dirty'" + unreadablePartialCLI
		args = append(args, project, number)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY operation_id DESC", args...)
	if err != nil {
		return nil, false, err
	}
	var pending []string
	for rows.Next() {
		var id, state string
		if err = rows.Scan(&id, &state); err != nil {
			break
		}
		if state == "dirty" {
			lost = append(lost, id)
		} else {
			pending = append(pending, id)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	for _, id := range pending {
		proof, err := deriveComparisonProof(ctx, tx, project, id)
		if err != nil && !storedRecordRefused(err) {
			return nil, false, err
		}
		if err != nil || proof.evidence == "" {
			lost = append(lost, id)
		} else {
			readable = true
		}
	}
	return lost, readable, nil
}

// retainedResults says why a lane is pending: a result nobody can read, an
// unfinished proof, or the findings of a partial CLI review.
type retainedResults struct{ unreadable, pending, partial bool }

func retainedChannelProgress(ctx context.Context, tx *sql.Tx, project string, repositoryID, number int64, channel string) (ComparisonState, retainedResults, error) {
	if channel != "cli" && channel != "hosted" {
		return ComparisonState{}, retainedResults{}, invalid()
	}
	var retained retainedResults
	var result ComparisonState
	err := tx.QueryRowContext(ctx, "SELECT "+comparisonDirtyExists+", "+comparisonPendingExists+", "+comparisonReadyExists,
		project, number, channel, project, number, channel, project, number, channel, repositoryID).Scan(&retained.unreadable, &retained.pending, &result.Covered)
	if err != nil {
		return ComparisonState{}, retainedResults{}, err
	}
	result.Pending = retained.pending
	if channel == "cli" {
		var damaged bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+retainedCLIResults+partialCLIPending+"), EXISTS(SELECT 1"+unreadablePartialCLI+")", project, number, project, number).Scan(&retained.partial, &damaged); err != nil {
			return ComparisonState{}, retainedResults{}, err
		}
		retained.unreadable = retained.unreadable || damaged
		result.Pending = result.Pending || retained.partial
	}
	if channel == "hosted" {
		ids, err := reviews.PendingExternalHosted(ctx, tx, project, repositoryID, number, 1)
		if err != nil {
			return ComparisonState{}, retainedResults{}, err
		}
		result.ExternalPending = len(ids) > 0
		if result.CaptureAttention, err = hostedUnreadImportExists(ctx, tx, project, number); err != nil {
			return ComparisonState{}, retainedResults{}, err
		}
		result.Pending = result.Pending || result.ExternalPending || result.CaptureAttention
		if !result.Covered {
			// A deliberately counted and fixed batch supplies earned channel
			// coverage for its original repository, across later head movement.
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_round_external_credits credit
 JOIN review_round_external_members member ON member.batch_id=credit.batch_id AND member.project_id=credit.project_id
 JOIN review_run_versions v ON v.project_id=member.project_id AND v.id=member.run_id AND v.pull_number=credit.pull_number AND v.finalized=1
 JOIN review_snapshots s ON s.project_id=v.project_id AND s.revision=v.version_revision
 WHERE credit.project_id=? AND credit.pull_number=? AND s.repository_id=?)`, project, number, repositoryID).Scan(&result.Covered)
			if err != nil {
				return ComparisonState{}, retainedResults{}, err
			}
		}
	}
	rounds, err := readRoundControl(ctx, tx, project, number, channel)
	if err != nil {
		return ComparisonState{}, retainedResults{}, err
	}
	result.RoundsConfigured = rounds.Configured
	result.RoundsComplete = rounds.Configured && (rounds.Closed || roundDone(rounds))
	return result, retained, nil
}

func coverageProof(ctx context.Context, tx EvidenceQuery, evidence ReviewEvidence, state ReviewAdjudication, channel string, allowUsablePartial bool) (bool, error) {
	if channel != "cli" && channel != "hosted" || channel == "cli" && evidence.Capture.Hosted != nil || channel == "hosted" && validateHostedEvidenceMetadata(evidence.Capture.Hosted, evidence.Anchor, evidence.Capture.Review) != nil {
		return false, adjudicationStorageError()
	}
	complete := evidence.Capture.Review.Complete && evidence.Capture.Review.Outcome == "completed"
	if state.Finalized {
		counts := state.FrozenCounts
		if !complete && !(allowUsablePartial && usablePartialCapture(evidence.Capture)) || counts == nil || counts.Found != int64(len(evidence.Capture.Review.Findings)) || counts.Accepted < 0 || counts.Routed < 0 || counts.Accepted > counts.Found-counts.Routed {
			return false, adjudicationStorageError()
		}
	}
	ready := complete && state.Finalized
	for _, finding := range state.Findings {
		if !validOperationalDecision(finding) {
			return false, adjudicationStorageError()
		}
		if finding.Disposition != "routed" && finding.RouteID != "" {
			return false, adjudicationStorageError()
		}
		if finding.Disposition == "unadjudicated" {
			if state.Finalized || finding.Reason != "" || finding.ActorID != "" || finding.DecidedAt != "" || finding.FixSHA != "" || finding.ProofNote != "" || finding.FixedAt != "" {
				return false, adjudicationStorageError()
			}
			ready = false
			continue
		}
		decided, err := time.Parse(time.RFC3339Nano, finding.DecidedAt)
		if strings.TrimSpace(finding.Reason) == "" || !identifier.MatchString(finding.ActorID) || err != nil || decided.IsZero() {
			return false, adjudicationStorageError()
		}
		if finding.Disposition == "routed" {
			route, err := projectedFindingRoute(ctx, tx, evidence, finding)
			if err != nil {
				return false, err
			}
			if _, err := receivingRouteResolved(route); err != nil {
				return false, err
			}
			continue
		}
		if finding.OperationalProof != nil {
			continue
		}
		if finding.FixSHA == "" {
			if finding.ProofNote != "" || finding.FixedAt != "" {
				return false, adjudicationStorageError()
			}
			if finding.Disposition == "accepted" {
				ready = false
			}
			continue
		}
		fixed, err := time.Parse(time.RFC3339Nano, finding.FixedAt)
		if finding.Disposition != "accepted" || !sha.MatchString(finding.FixSHA) || strings.TrimSpace(finding.ProofNote) == "" || err != nil || fixed.IsZero() {
			return false, adjudicationStorageError()
		}
	}
	return ready, nil
}
