package reviews

import (
	"context"
	"database/sql"
	"errors"
)

// readStartedAhead returns the PRs this review started before because their
// queue check took longer than the scheduler's two-minute limit.
func readStartedAhead(ctx context.Context, tx *sql.Tx, project string, run RunSummary) ([]int64, error) {
	if run.Source != nativeSource {
		return nil, nil
	}
	var stored string
	err := tx.QueryRowContext(ctx, `SELECT a.started_ahead_json FROM review_execution_evidence e JOIN review_execution_attempts a ON a.id=e.attempt_id AND a.project_id=e.project_id WHERE e.id=? AND e.project_id=?`, run.SourceRunID, project).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pulls []int64
	if err := strictStoredJSON(stored, &pulls); err != nil {
		return nil, err
	}
	return pulls, nil
}
