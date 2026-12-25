package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

const maxExternalRoundMembers = 10

// creditExternalHostedRound counts one explicitly selected, finalized batch.
// The caller owns authentication and settlement in this same writer transaction.
func creditExternalHostedRound(ctx context.Context, tx *sql.Tx, project string, pull int64, batchID string, runIDs []string, accepted int64, at string) error {
	if !roundScope(project, pull, "hosted") || !identifier.MatchString(batchID) || isInstalledV7LateHostedCredit(batchID) || len(runIDs) < 1 || len(runIDs) > maxExternalRoundMembers || accepted < 0 || accepted > 100 || !roundTime(at) {
		return invalid()
	}
	ids := slices.Clone(runIDs)
	slices.Sort(ids)
	for i, id := range ids {
		if !identifier.MatchString(id) || i > 0 && ids[i-1] == id {
			return invalid()
		}
	}
	var oldProject, oldAt string
	var oldPull, oldAccepted int64
	err := tx.QueryRowContext(ctx, `SELECT project_id,pull_number,accepted,completed_at FROM review_round_external_credits WHERE batch_id=?`, batchID).Scan(&oldProject, &oldPull, &oldAccepted, &oldAt)
	if err == nil {
		if oldProject != project || oldPull != pull || oldAccepted != accepted || oldAt != at {
			return externalRoundConflict()
		}
		members, readErr := externalRoundMembers(ctx, tx, project, batchID)
		if readErr != nil {
			return readErr
		}
		if !slices.Equal(members, ids) {
			return externalRoundConflict()
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	c, err := readRoundRecord(ctx, tx, project, pull, "hosted")
	if err != nil {
		return err
	}
	if !c.Configured {
		return roundDenied("review_round_unconfigured", "Configure additional Hosted rounds before counting an external batch.")
	}
	if err = checkRoundOpen(c.RoundControl); err != nil {
		return err
	}
	if _, err = readRoundGrant(ctx, tx, project, pull, "hosted", c.grantRevision, c.Epoch); err != nil {
		return err
	}
	var busy bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations WHERE project_id=? AND pull_number=? AND channel='hosted' AND state IN ('preparing','posting','active','uncertain'))
 OR EXISTS(SELECT 1 FROM projects p JOIN review_execution_reservations r ON r.repository_id=p.github_repository_id WHERE p.id=? AND r.pull_number=? AND r.action_class='hosted')`, project, pull, project, pull).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return roundDenied("review_round_inflight", "Finish the Hosted work already underway before counting an external batch.")
	}
	queued, adjudication, err := roundOccupancyStages(ctx, tx, c, "")
	if err != nil {
		return err
	}
	if !c.cumulative {
		adjudication, err = roundUnfinalizedOccupancy(ctx, tx, c, "")
		if err != nil {
			return err
		}
	}
	if adjudication != 0 {
		return roundDenied("review_round_inflight", "Finalize the earlier native Hosted result before counting an external batch.")
	}
	used, err := roundCompletionCount(ctx, tx, project, pull, "hosted", c.Epoch)
	if err != nil {
		return err
	}
	if used != c.Used {
		return roundUnavailable()
	}
	if !roundHasCapacity(c.RoundControl, queued) {
		return roundDenied("review_round_capacity", "The remaining Hosted rounds are reserved by queued work.")
	}
	for _, id := range ids {
		var exists bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_round_external_members WHERE project_id=? AND run_id=?)`, project, id).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return externalRoundConflict()
		}
	}
	if err = validateExternalRoundAccepted(ctx, tx, project, pull, ids, accepted); err != nil {
		return err
	}
	if err = validateExternalRoundProviderIDs(ctx, tx, project, pull, ids); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO review_round_external_credits(batch_id,project_id,pull_number,channel,epoch,revision,ordinal,accepted,completed_at) VALUES(?,?,?,'hosted',?,?,?,?,?)`, batchID, project, pull, c.Epoch, c.Revision, used+1, accepted, at); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err = tx.ExecContext(ctx, `INSERT INTO review_round_external_members(project_id,run_id,batch_id) VALUES(?,?,?)`, project, id, batchID); err != nil {
			return err
		}
	}
	return writeRoundCompletionProgress(ctx, tx, &c, accepted, at)
}

// The observer can retain another publication for edited provider content.
// A credited round binds the provider reviews, not just the publication.
func validateExternalRoundProviderIDs(ctx context.Context, tx *sql.Tx, project string, pull int64, ids []string) error {
	var repository int64
	if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, project).Scan(&repository); err != nil {
		return err
	}
	selected := make(map[int64]struct{})
	for _, id := range ids {
		run := reviews.RunSummary{ID: id}
		if err := tx.QueryRowContext(ctx, `SELECT source_run_id,head_sha FROM review_run_versions
			WHERE project_id=? AND id=? ORDER BY version_revision DESC LIMIT 1`, project, id).Scan(&run.SourceRunID, &run.HeadSHA); err != nil {
			return err
		}
		identity, err := reviews.ReadExternalHostedIdentity(ctx, tx, project, repository, pull, run)
		if err != nil {
			return err
		}
		for _, n := range identity.ReviewIDs {
			if _, exists := selected[n]; exists {
				return externalRoundConflict()
			}
			selected[n] = struct{}{}
		}
	}
	if len(selected) == 0 {
		return nil
	}

	// Stream indexed history one bounded identity at a time. Identities
	// outlive their run bodies and the check must cover every epoch.
	rows, err := tx.QueryContext(ctx, `SELECT m.run_id,
		 CASE WHEN x.repository_id=? AND x.pull_number=? THEN x.source_run_id END,
		 x.head_sha,x.provider_attempt_id,
		 CASE WHEN typeof(x.review_ids_json)='text' AND octet_length(x.review_ids_json)<=8192 THEN x.review_ids_json END
		 FROM review_round_external_credits c
		 CROSS JOIN review_round_external_members m INDEXED BY review_round_external_members_batch ON m.batch_id=c.batch_id
		 LEFT JOIN review_external_hosted_identities x ON x.project_id=m.project_id AND x.run_id=m.run_id AND m.project_id=c.project_id
		 WHERE c.project_id=? AND c.pull_number=? AND c.channel='hosted'`,
		repository, pull, project, pull)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var source, head, attempt, raw sql.NullString
		if err := rows.Scan(&id, &source, &head, &attempt, &raw); err != nil {
			return err
		}
		prior := reviews.ExternalHostedIdentityTuple{SourceRunID: source.String, HeadSHA: head.String, ProviderAttemptID: attempt.String}
		if !source.Valid || !head.Valid || !attempt.Valid || !raw.Valid ||
			len(raw.String) > reviews.ExternalHostedIdentityMaxReviewBytes ||
			json.Unmarshal([]byte(raw.String), &prior.ReviewIDs) != nil || !prior.Valid() ||
			reviews.ExternalHostedRunID(project, source.String) != id {
			return roundUnavailable()
		}
		canonical, _ := json.Marshal(prior.ReviewIDs)
		if string(canonical) != raw.String {
			return roundUnavailable()
		}
		for _, n := range prior.ReviewIDs {
			if _, exists := selected[n]; exists {
				return externalRoundConflict()
			}
		}
	}
	return rows.Err()
}

func externalRoundConflict() error {
	return roundDenied("review_round_external_conflict", "This external Hosted batch or one of its runs has already been counted.")
}

func roundCompletionCount(ctx context.Context, q EvidenceQuery, project string, pull int64, channel string, epoch int64) (int64, error) {
	var count int64
	const native = `SELECT count(*) FROM review_round_completions WHERE project_id=? AND pull_number=? AND channel=? AND epoch=?`
	if channel != "hosted" {
		err := q.QueryRowContext(ctx, native, project, pull, channel, epoch).Scan(&count)
		return count, err
	}
	err := q.QueryRowContext(ctx, `SELECT (`+native+`) + (SELECT count(*) FROM review_round_external_credits WHERE project_id=? AND pull_number=? AND channel='hosted' AND epoch=?)`, project, pull, channel, epoch, project, pull, epoch).Scan(&count)
	return count, err
}

func externalRoundMembers(ctx context.Context, q EvidenceQuery, project, batchID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT project_id,run_id FROM review_round_external_members WHERE batch_id=? ORDER BY run_id LIMIT ?`, batchID, maxExternalRoundMembers+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var owner, id string
		if err = rows.Scan(&owner, &id); err != nil {
			return nil, err
		}
		if owner != project || !identifier.MatchString(id) {
			return nil, roundUnavailable()
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) < 1 || len(ids) > maxExternalRoundMembers {
		return nil, roundUnavailable()
	}
	return ids, nil
}

func validateExternalRoundAccepted(ctx context.Context, q EvidenceQuery, project string, pull int64, ids []string, accepted int64) error {
	var repository, sum int64
	for _, id := range ids {
		proof, err := reviews.ReadExternalHostedFinalizedRunProof(ctx, q, project, pull, id)
		if err != nil {
			return err
		}
		if repository != 0 && repository != proof.RepositoryID || proof.Accepted < 0 || proof.Accepted > 100-sum {
			return roundUnavailable()
		}
		repository = proof.RepositoryID
		sum += proof.Accepted
	}
	if sum != accepted {
		return roundUnavailable()
	}
	return nil
}

// The installed v7 writer used the original operation as the late-credit
// batch identity. Ordinary external settlements use their own batch IDs.
func isInstalledV7LateHostedCredit(batch string) bool {
	return strings.HasPrefix(batch, "review_operation_")
}

func validateInstalledV7LateHostedCredit(ctx context.Context, q EvidenceQuery, c *roundRecord, batch string, revision, ordinal, nonDry int64, members []string) error {
	if c.Channel != "hosted" || len(members) != 1 {
		return roundUnavailable()
	}
	var head string
	var grantRevision int64
	err := q.QueryRowContext(ctx, `SELECT o.head_sha,b.grant_revision FROM review_operations o
	 JOIN review_round_operation_bindings b ON b.operation_id=o.id AND b.project_id=o.project_id AND b.pull_number=o.pull_number AND b.channel=o.channel
	 JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.operation_id=o.id AND a.project_id=o.project_id
	 WHERE o.id=? AND o.project_id=? AND o.pull_number=? AND o.channel='hosted' AND o.state='cancelled'
	 AND o.reason IN ('operator_abandoned_pending','hosted_ended_without_result')
	 AND a.state='cancelled' AND a.external_id<>'' AND b.epoch=?`,
		batch, c.ProjectID, c.PullNumber, c.Epoch).Scan(&head, &grantRevision)
	if err != nil {
		return err
	}
	original, err := readRoundGrant(ctx, q, c.ProjectID, c.PullNumber, c.Channel, grantRevision, c.Epoch)
	if err != nil {
		return err
	}
	var historical bool
	if err := q.QueryRowContext(ctx, `SELECT epoch>? FROM review_round_controls WHERE project_id=? AND pull_number=? AND channel='hosted'`,
		c.Epoch, c.ProjectID, c.PullNumber).Scan(&historical); err != nil {
		return err
	}
	if grantRevision > c.grantRevision || ordinal <= original.Used ||
		(!c.cumulative || historical) && !original.MaximumUnbounded && ordinal > original.Maximum ||
		!historical && !c.cumulative && grantRevision != c.grantRevision ||
		revision != c.Revision && (!historical || revision != grantRevision) {
		return roundUnavailable()
	}
	through, err := readInstalledV7HostedCreditBoundary(ctx, q)
	if err != nil {
		return err
	}
	return reviews.ValidateLateHostedRound(ctx, q, c.ProjectID, members[0], c.PullNumber, head, nonDry, through)
}

// Protect installed credits from a subsequent clock correction. The chosen
// replacement must have issued strictly before its credit, so recording new
// issuance at the retained boundary (or later) cannot displace the replacement.
func installedLateHostedIssuanceStamp(ctx context.Context, q EvidenceQuery, operation, at string) (string, error) {
	recorded, ok := attemptRecordedTime(at)
	if !ok {
		return "", attemptTimingError()
	}
	rows, err := q.QueryContext(ctx, `SELECT c.completed_at FROM review_round_operation_bindings b
	 JOIN review_round_external_credits c USING(project_id,pull_number,channel,epoch)
	 JOIN review_round_operation_bindings original ON original.operation_id=c.batch_id
	  AND (original.project_id,original.pull_number,original.channel,original.epoch,original.grant_revision)
	    =(b.project_id,b.pull_number,b.channel,b.epoch,b.grant_revision)
	 WHERE b.operation_id=? AND b.channel='hosted' AND c.batch_id GLOB 'review_operation_*'`, operation)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var cutoff string
		if err := rows.Scan(&cutoff); err != nil {
			return "", err
		}
		boundary, ok := attemptRecordedTime(cutoff)
		if !ok {
			return "", roundUnavailable()
		}
		if boundary.After(recorded) {
			recorded, at = boundary, cutoff
		}
	}
	return at, rows.Err()
}

// A replacement is the first issued action in the same round grant after
// local abandonment and before the old publication is recorded. A later
// request, or a request after a new grant, is separate work.
func lateHostedReplacement(ctx context.Context, q EvidenceQuery, prior Operation, epoch int64, through string) (string, error) {
	start, startOK := attemptRecordedTime(prior.UpdatedAt)
	end, endOK := attemptRecordedTime(through)
	if !startOK || !endOK {
		return "", roundUnavailable()
	}
	rows, err := q.QueryContext(ctx, `SELECT o.id,a.external_id,t.external_id,t.created_at
 FROM review_round_operation_bindings b
 JOIN review_operations o ON o.id=b.operation_id
 JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.operation_id=o.id AND a.project_id=o.project_id
 JOIN review_round_operation_bindings original ON original.operation_id=? AND original.grant_revision=b.grant_revision
 LEFT JOIN review_execution_transitions t ON t.attempt_id=a.id AND t.revision=(
   SELECT revision FROM review_execution_transitions
   WHERE attempt_id=a.id AND external_id<>'' ORDER BY revision LIMIT 1)
 WHERE b.project_id=? AND b.pull_number=? AND b.channel='hosted' AND b.epoch=?
 AND o.id<>? AND a.external_id<>''`, prior.ID, prior.ProjectID, prior.PullNumber, epoch, prior.ID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var replacement string
	var first time.Time
	for rows.Next() {
		var id, externalID string
		var recordedID, recordedAt sql.NullString
		if err := rows.Scan(&id, &externalID, &recordedID, &recordedAt); err != nil {
			return "", err
		}
		// Without retained issuance proof this candidate needs its own completion.
		if !recordedID.Valid || recordedID.String != externalID || !recordedAt.Valid {
			continue
		}
		issued, ok := attemptRecordedTime(recordedAt.String)
		if !ok {
			return "", roundUnavailable()
		}
		if issued.Before(start) || !issued.Before(end) {
			continue
		}
		if replacement == "" || issued.Before(first) || issued.Equal(first) && id < replacement {
			replacement, first = id, issued
		}
	}
	return replacement, rows.Err()
}

// lateHostedReplacementMemo is owned by a single round snapshot validation.
type lateHostedReplacementMemo map[string]string

func (m lateHostedReplacementMemo) resolve(ctx context.Context, q EvidenceQuery, prior Operation, epoch int64, through string) (string, error) {
	// Each retained credit is unique for this globally unique prior operation.
	// Cache successful resolutions, including the absence of a replacement.
	if replacement, ok := m[prior.ID]; ok {
		return replacement, nil
	}
	replacement, err := lateHostedReplacement(ctx, q, prior, epoch, through)
	if err == nil && m != nil {
		m[prior.ID] = replacement
	}
	return replacement, err
}

func lateHostedCreditCoversReplacement(ctx context.Context, q EvidenceQuery, project string, pull, epoch int64, operationID string, memo lateHostedReplacementMemo) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT prior.id,prior.updated_at,c.completed_at FROM review_round_external_credits c
 JOIN review_operations prior ON prior.id=c.batch_id AND prior.project_id=c.project_id
 JOIN review_operations current ON current.id=? AND current.project_id=c.project_id AND current.pull_number=c.pull_number AND current.channel=c.channel
 WHERE c.project_id=? AND c.pull_number=? AND c.channel='hosted' AND c.epoch=?
 AND prior.state='cancelled' AND prior.reason IN ('operator_abandoned_pending','hosted_ended_without_result')
`, operationID, project, pull, epoch)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	type candidate struct {
		prior   Operation
		through string
	}
	var candidates []candidate
	for rows.Next() {
		c := candidate{prior: Operation{ProjectID: project, PullNumber: pull}}
		if err = rows.Scan(&c.prior.ID, &c.prior.UpdatedAt, &c.through); err != nil {
			return false, err
		}
		candidates = append(candidates, c)
	}
	if err = rows.Err(); err != nil {
		return false, err
	}
	// A replacement lookup can need another query on the same handle.
	// Release the cursor before consulting the memo on a single-connection DB.
	if err = rows.Close(); err != nil {
		return false, err
	}
	for _, c := range candidates {
		replacement, err := memo.resolve(ctx, q, c.prior, epoch, c.through)
		if err != nil || replacement == operationID {
			return replacement == operationID, err
		}
	}
	return false, nil
}

// A native alias found after external settlement can still finalize its own
// evidence, but the underlying provider result cannot earn another round.
func hasCreditedNativeHostedAlias(ctx context.Context, q EvidenceQuery, project string, pull int64, hosted *HostedEvidenceMetadata) (bool, error) {
	source := nativeHostedExternalSourceID(hosted)
	if source == "" {
		return false, nil
	}
	var owner string
	var number int64
	err := q.QueryRowContext(ctx, `SELECT c.project_id,c.pull_number FROM review_round_external_members m JOIN review_round_external_credits c USING(batch_id) WHERE m.project_id=? AND m.run_id=?`, project, reviews.ExternalHostedRunID(project, source)).Scan(&owner, &number)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if owner != project || number != pull {
		return false, roundUnavailable()
	}
	return true, nil
}
