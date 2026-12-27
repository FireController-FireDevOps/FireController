package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// The admitted operation is the batch identity, so one posted command can
// earn at most one round even if GitHub exposes more than one publication.
func recordLateHostedResult(ctx context.Context, tx *sql.Tx, target lifecycleTarget, run reviews.RunInput, originalOperation string) error {
	op, err := readOperationBase(ctx, tx, target.project, originalOperation)
	if err != nil {
		return err
	}
	if !hostedLateResultEligible(op.State, op.Reason) || op.PullNumber != target.number || op.Channel != "hosted" || op.HeadSHA != run.HeadSHA {
		return roundUnavailable()
	}
	a, err := readAttempt(ctx, tx, target.project, op.AttemptID)
	if err != nil {
		return err
	}
	activity, err := readAttemptActivity(ctx, tx, op, a.ExternalID)
	if err != nil {
		return err
	}
	if activity != nil && !activity.PublicationRetained {
		activity.PublicationRetained = true
		body, err := json.Marshal(activity)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE review_activity_evidence SET body_json=? WHERE attempt_id=? AND project_id=?`, string(body), a.ID, target.project); err != nil {
			return err
		}
	}
	var epoch, grant int64
	err = tx.QueryRowContext(ctx, `SELECT epoch,grant_revision FROM review_round_operation_bindings WHERE operation_id=? AND project_id=? AND pull_number=? AND channel='hosted'`, op.ID, target.project, target.number).Scan(&epoch, &grant)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // An ungranted operation cannot consume a later grant.
	}
	if err != nil {
		return err
	}
	// A replacement can itself be abandoned or superseded. Both results
	// then arrive through this archive path, in either order.
	covered, err := lateHostedCreditCoversReplacement(ctx, tx, target.project, target.number, epoch, op.ID)
	if err != nil || covered {
		return err
	}
	at := stamp()
	replacement, err := lateHostedReplacement(ctx, tx, op, epoch, at)
	if err != nil {
		return err
	}
	if replacement != "" {
		var credited bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_round_completions WHERE operation_id=?1)
 OR EXISTS(SELECT 1 FROM review_round_external_credits WHERE batch_id=?1)`, replacement).Scan(&credited); err != nil || credited {
			return err
		}
	}
	c, err := readRoundRecord(ctx, tx, target.project, target.number, "hosted")
	if err != nil {
		return err
	}
	original, err := readRoundGrant(ctx, tx, target.project, target.number, "hosted", grant, epoch)
	if err != nil {
		return err
	}
	used, err := roundCompletionCount(ctx, tx, target.project, target.number, "hosted", epoch)
	if err != nil {
		return err
	}
	// Closing the lane only stops new requests. The original result can still
	// earn its admitted slot. If a replacement already filled the remaining
	// grant, keep both results and leave the bounded round count alone.
	eligibility := c
	eligibility.Closed = false
	if !roundCreditable(eligibility, original, epoch, grant, used) {
		return nil
	}
	revision := grant
	if epoch == c.Epoch {
		revision = c.Revision
	}
	id := reviews.ExternalHostedRunID(target.project, run.SourceRunID)
	if id == "" {
		return roundUnavailable()
	}
	// Finding decisions remain pending. Only an explicitly empty provider
	// inventory can advance the clean streak immediately.
	nonDry := int64(0)
	if run.Found > 0 {
		nonDry = 1
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO review_round_external_credits(batch_id,project_id,pull_number,channel,epoch,revision,ordinal,accepted,completed_at)
 VALUES(?,?,?,'hosted',?,?,?,?,?) ON CONFLICT(batch_id) DO NOTHING`, op.ID, target.project, target.number, epoch, revision, used+1, nonDry, at)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO review_round_external_members(project_id,run_id,batch_id) VALUES(?,?,?)`, target.project, id, op.ID); err != nil {
		return err
	}
	if epoch != c.Epoch {
		return nil
	}
	return writeRoundCompletionProgress(ctx, tx, &c, nonDry, at)
}

func isLateHostedCredit(batch string) bool {
	return strings.HasPrefix(batch, "review_operation_")
}

func validateLateHostedRound(ctx context.Context, q EvidenceQuery, project string, pull, epoch int64, batch string, members []string, nonDry int64) error {
	if len(members) != 1 {
		return roundUnavailable()
	}
	var head string
	err := q.QueryRowContext(ctx, `SELECT o.head_sha FROM review_operations o
 JOIN review_round_operation_bindings b ON b.operation_id=o.id AND b.project_id=o.project_id AND b.pull_number=o.pull_number AND b.channel=o.channel
 JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.operation_id=o.id AND a.project_id=o.project_id
 WHERE o.id=? AND o.project_id=? AND o.pull_number=? AND o.channel='hosted'
 AND `+lateHostedResultSQL("o")+` AND a.state=o.state AND a.external_id<>'' AND b.epoch=?`,
		batch, project, pull, epoch).Scan(&head)
	if err != nil {
		return err
	}
	return reviews.ValidateLateHostedRound(ctx, q, project, members[0], pull, head, nonDry)
}

// A replacement is the first issued action in the same round grant after
// local settlement and before the old publication is recorded. A later
// request, or a request after a new grant, is separate work.
func lateHostedReplacement(ctx context.Context, q EvidenceQuery, prior Operation, epoch int64, through string) (string, error) {
	var replacement string
	err := q.QueryRowContext(ctx, `SELECT o.id FROM review_round_operation_bindings b
 JOIN review_operations o ON o.id=b.operation_id
 JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.operation_id=o.id AND a.project_id=o.project_id
 JOIN review_round_operation_bindings original ON original.operation_id=? AND original.grant_revision=b.grant_revision
 WHERE b.project_id=? AND b.pull_number=? AND b.channel='hosted' AND b.epoch=?
 AND o.created_at>=? AND o.created_at<=? AND a.external_id<>''
 ORDER BY o.created_at,o.id LIMIT 1`, prior.ID, prior.ProjectID, prior.PullNumber, epoch, prior.UpdatedAt, through).Scan(&replacement)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return replacement, err
}

func lateHostedCreditCoversReplacement(ctx context.Context, q EvidenceQuery, project string, pull, epoch int64, operationID string) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT prior.id,prior.updated_at,c.completed_at FROM review_round_external_credits c
 JOIN review_operations prior ON prior.id=c.batch_id AND prior.project_id=c.project_id
 JOIN review_operations current ON current.id=? AND current.project_id=c.project_id AND current.pull_number=c.pull_number AND current.channel=c.channel
 WHERE c.project_id=? AND c.pull_number=? AND c.channel='hosted' AND c.epoch=?
 AND `+lateHostedResultSQL("prior")+`
 AND current.created_at>=prior.updated_at AND current.created_at<=c.completed_at`, operationID, project, pull, epoch)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		prior := Operation{ProjectID: project, PullNumber: pull}
		var through string
		if err = rows.Scan(&prior.ID, &prior.UpdatedAt, &through); err != nil {
			return false, err
		}
		replacement, err := lateHostedReplacement(ctx, q, prior, epoch, through)
		if err != nil || replacement == operationID {
			return replacement == operationID, err
		}
	}
	return false, rows.Err()
}
