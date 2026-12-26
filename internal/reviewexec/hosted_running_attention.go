package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// hostedRunningHeader opts a wait response into whether a Hosted review runs
// on the PR's current head, so its agent can hold a push that would stop it.
// Strict older clients never send it, so their response shapes stay unchanged.
const hostedRunningHeader = "X-FC-Hosted-Running"

func hostedRunningRequested(r *http.Request) bool {
	return len(r.Header.Values(hostedRunningHeader)) == 1 && r.Header.Get(hostedRunningHeader) == "1"
}

// readHostedRunning names the PRs whose current head has a posted Hosted
// review without a result. A review the PR already moved away from is left
// out: another push can't cost it more. Best effort, like the other attention
// reads: a failed read leaves the PRs out rather than failing the wait.
func (e *Engine) readHostedRunning(ctx context.Context, scope core.Scope, numbers []int64) map[int64]bool {
	if len(numbers) == 0 || len(numbers) > 100 {
		return nil
	}
	pulls, err := json.Marshal(numbers)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	out := map[int64]bool{}
	if e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT o.pull_number FROM review_operations o
 JOIN review_current_pulls c ON c.project_id=o.project_id AND c.number=o.pull_number
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE o.project_id=? AND o.pull_number IN (SELECT value FROM json_each(?)) AND o.channel='hosted'
 AND o.state IN ('posting','active','uncertain') AND o.head_sha=v.head_sha AND v.state='open'`, scope.ProjectID, string(pulls))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var number int64
			if err = rows.Scan(&number); err != nil {
				return err
			}
			out[number] = true
		}
		return rows.Err()
	}) != nil {
		return nil
	}
	return out
}

// hostedMovedQuiet is how long a PR's head must stay unchanged before a
// review lost to a push is asked for again, so pushes that are still arriving
// don't stop the replacement too.
const hostedMovedQuiet = 5 * time.Minute

// HostedHeadQuiet counts only the latest uninterrupted run of this head.
// Pushing an earlier SHA back to the branch starts a new quiet period.
func (e *Engine) HostedHeadQuiet(ctx context.Context, project string, pull int64, head string, now time.Time) (bool, error) {
	var first string
	if err := readOnly(ctx, e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT s.recorded_at FROM review_pull_versions v
 JOIN review_snapshots s ON s.project_id=v.project_id AND s.revision=v.version_revision
 WHERE v.project_id=?1 AND v.number=?2 AND v.head_sha=?3
 AND v.version_revision>coalesce((SELECT max(version_revision) FROM review_pull_versions
 WHERE project_id=?1 AND number=?2 AND head_sha<>?3),0)
 ORDER BY v.version_revision LIMIT 1`, project, pull, head).Scan(&first)
	}); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	at, err := time.Parse(time.RFC3339Nano, first)
	return err == nil && now.Sub(at) >= hostedMovedQuiet, err
}
