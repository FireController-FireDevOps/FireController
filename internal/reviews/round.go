package reviews

import (
	"context"
	"database/sql"
)

// readRound numbers a completed review among its PR's completed reviews of the
// same kind, in the PR page's own order, so both pages show the same number.
func readRound(ctx context.Context, tx *sql.Tx, project, snapshot string, run RunSummary) (int64, error) {
	if run.Outcome != "completed" {
		return 0, nil
	}
	var round int64
	err := tx.QueryRowContext(ctx, `WITH selected AS (SELECT id,run_order,coalesce(nullif(finished_at,''),started_at) AS raw_time
 FROM review_runs WHERE project_id=? AND snapshot_id=? AND pull_number=? AND channel=? AND outcome='completed'),
 normalized AS (SELECT *,`+normalizedTimelineTimeSQL+` AS timeline_time FROM selected),
 ordered AS (SELECT id,run_order,`+timelineKeySQL+` AS timeline_key FROM normalized)
 SELECT count(*) FROM ordered WHERE (timeline_key,run_order,id)<=(SELECT timeline_key,run_order,id FROM ordered WHERE id=?)`,
		project, snapshot, run.PullNumber, run.Channel, run.ID).Scan(&round)
	return round, err
}
