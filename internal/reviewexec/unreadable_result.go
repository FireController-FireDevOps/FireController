package reviewexec

import (
	"context"
	"database/sql"
	"strings"
)

// resultHold finds a lane whose unreadable result holds the merge while no
// review that could replace it is left. With reviews left, the next one does
// it and nobody needs to act.
func resultHold(ctx context.Context, tx *sql.Tx, project string, pull int64, channel string) (*RecordHold, error) {
	var repository int64
	var open, pending bool
	if err := tx.QueryRowContext(ctx, `SELECT p.github_repository_id,EXISTS(SELECT 1 FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=?1 AND c.number=?2 AND v.state='open'),
 EXISTS(SELECT 1 FROM review_operations o WHERE o.project_id=?1 AND o.pull_number=?2 AND o.channel=?3 AND o.state IN `+roundPendingStates+`)
 FROM projects p WHERE p.id=?1`, project, pull, channel).Scan(&repository, &open, &pending); err != nil || !open || pending {
		return nil, err
	}
	state, lost, err := owedReviewProgress(ctx, tx, project, repository, pull, channel)
	if err != nil {
		if damaged, err := damagedRecord(ctx, err); err != nil || !damaged {
			return nil, err
		}
		return nil, nil // Another hold covers it.
	}
	waiting := lost[:0]
	for _, operation := range lost {
		replaced, err := lostResultReplaced(ctx, tx, project, repository, operation)
		if err != nil {
			return nil, err
		}
		if !replaced {
			waiting = append(waiting, operation)
		}
	}
	// Findings to decide come first: a decided newer result may be the answer.
	if len(waiting) == 0 || state.Pending {
		return nil, nil
	}
	record, err := readRoundRecord(ctx, tx, project, pull, channel)
	if err != nil {
		if damaged, err := damagedRecord(ctx, err); err != nil || !damaged {
			return nil, err
		}
		return nil, nil
	}
	if record.Configured && !record.Closed && !state.RoundsComplete {
		return nil, nil
	}
	left, err := readRoundsLeft(ctx, tx, project, pull, channel)
	if err != nil {
		return nil, err
	}
	hold := RecordHold{ProjectID: project, PullNumber: pull, Record: recordResult, Channel: channel, Used: left.control.Used, left: &left}
	kept := keptRows{}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(waiting)), ",")
	args := make([]any, 0, len(waiting))
	for _, operation := range waiting {
		args = append(args, operation)
	}
	for _, table := range []string{"review_comparison_proofs", "review_execution_evidence"} {
		if err := kept.add(ctx, tx, table, `operation_id IN (`+marks+`) ORDER BY operation_id`, args...); err != nil {
			return nil, err
		}
	}
	return &hold, hold.seal(kept)
}
