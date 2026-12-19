package jobs

import (
	"context"
	"database/sql"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

func readQuietTimeout(ctx context.Context, tx *sql.Tx, project, job string) (int, error) {
	var seconds int
	err := tx.QueryRowContext(ctx, `SELECT quiet_timeout_seconds FROM job_wait_clocks WHERE project_id=? AND job_id=?`, project, job).Scan(&seconds)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err == nil && (seconds < 0 || seconds > jobblocker.MaxQuietSeconds) {
		err = core.Fail("storage_unavailable", "Stored job quiet timeout is unavailable.", 500)
	}
	return seconds, err
}
