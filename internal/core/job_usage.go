package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// RefreshJobUsage tracks the union of confirmed holds on the assignee and
// workers named by live waits. A reading can only pause time up to its own
// expiry, even if the server stops before the next report. Use job="" to
// reconcile the project's outstanding jobs on a computer report.
func RefreshJobUsage(ctx context.Context, tx *sql.Tx, project, job string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT host,record_json FROM computers
 WHERE project_id=? AND CASE WHEN json_valid(record_json) THEN json_extract(record_json,'$.codex.held') END=1`, project)
	if err != nil {
		return err
	}
	defer rows.Close()
	held := map[string]int64{}
	for rows.Next() {
		var host, raw string
		if err := rows.Scan(&host, &raw); err != nil {
			return err
		}
		var r computers.Record
		if json.Unmarshal([]byte(raw), &r) != nil {
			continue
		}
		if until := r.HoldUntil(now); until != 0 {
			workers, err := CodexWorkers(ctx, tx, project, host)
			if err != nil {
				return err
			}
			for _, w := range workers {
				held[w] = until
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	at := now.Unix()
	if len(held) == 0 {
		_, err := tx.ExecContext(ctx, `UPDATE job_usage_holds SET until_unix=? WHERE project_id=? AND (?='' OR job_id=?) AND started_unix<=? AND until_unix>?`, at, project, job, job, at, at)
		return err
	}
	raw, err := json.Marshal(held)
	if err != nil {
		return err
	}
	// A new overlapping hold extends the same interval. If a worker moves,
	// shorten it to the remaining hold (or end it immediately).
	_, err = tx.ExecContext(ctx, `WITH workers AS (SELECT key worker,value expiry FROM json_each(?1)),
 wanted AS (
   SELECT j.id job_id,w.expiry FROM workers w JOIN jobs j ON j.project_id=?2 AND j.worker_id=w.worker
     WHERE j.status<>'completed' AND (?3='' OR j.id=?3)
   UNION ALL
   SELECT b.job_id,w.expiry FROM workers w JOIN job_typed_blockers b ON b.project_id=?2 AND b.target_worker=w.worker
     JOIN jobs j ON j.project_id=b.project_id AND j.id=b.job_id
     WHERE j.status<>'completed' AND (?3='' OR j.id=?3)
   UNION ALL
   SELECT job_id,?4 FROM job_usage_holds WHERE project_id=?2 AND until_unix>?4 AND (?3='' OR job_id=?3)
 )
 INSERT INTO job_usage_holds(project_id,job_id,started_unix,until_unix)
 SELECT ?2,w.job_id,coalesce(h.started_unix,?4),max(w.expiry)
 FROM wanted w LEFT JOIN job_usage_holds h ON h.project_id=?2 AND h.job_id=w.job_id
 AND h.started_unix<=?4 AND h.until_unix>=?4
 GROUP BY w.job_id,h.started_unix
 ON CONFLICT(project_id,job_id,started_unix) DO UPDATE SET until_unix=excluded.until_unix
 WHERE until_unix<>excluded.until_unix`, string(raw), project, job, at)
	return err
}
