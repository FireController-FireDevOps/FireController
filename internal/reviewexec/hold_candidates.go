package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
)

// Only the project-wide list uses this index probe. Decisions and fixes
// still use their original validators. A hit means "check", never "damaged".
type holdCandidates struct {
	pause, findings bool
	rounds, result  [2]bool
}

var holdChannels = [...]string{"cli", "hosted"}

// Probe the saved queue in the same snapshot as the detailed checks.
// Consider both sides of a missing round control. For results, unreadableResults
// can only return dirty/pending proofs or a failed partial CLI capture. Do
// not decode captures here. The full reader owns their validation.
func listHoldCandidates(ctx context.Context, tx *sql.Tx, project string, queue []int64) (map[int64]holdCandidates, error) {
	body, err := json.Marshal(queue)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.value,
 EXISTS(SELECT 1 FROM review_pull_scheduling WHERE project_id=?1 AND pull_number=q.value),
 EXISTS(SELECT 1 FROM review_adoption_targets WHERE project_id=?1 AND pull_number=q.value)
 OR EXISTS(SELECT 1 FROM review_route_policy_invalidations WHERE project_id=?1 AND target_pull_number=q.value)
 OR EXISTS(SELECT 1 FROM review_route_policy_facts WHERE project_id=?1 AND target_pull_number=q.value AND active=1 AND pending=1)
 OR EXISTS(SELECT 1 FROM review_route_entries WHERE project_id=?1 AND target_pull_number=q.value AND pending=1),
 EXISTS(SELECT 1 FROM review_round_controls WHERE project_id=?1 AND pull_number=q.value AND channel='cli')
 OR EXISTS(SELECT 1 FROM review_round_changes WHERE project_id=?1 AND pull_number=q.value AND channel='cli'),
 EXISTS(SELECT 1 FROM review_round_controls WHERE project_id=?1 AND pull_number=q.value AND channel='hosted')
 OR EXISTS(SELECT 1 FROM review_round_changes WHERE project_id=?1 AND pull_number=q.value AND channel='hosted'),
 EXISTS(SELECT 1 FROM review_comparison_proofs WHERE project_id=?1 AND pull_number=q.value AND channel='cli' AND state IN ('dirty','pending'))
 OR EXISTS(SELECT 1 FROM review_operations WHERE project_id=?1 AND pull_number=q.value AND channel='cli' AND state IN ('failed','cancelled','rate_limited')),
 EXISTS(SELECT 1 FROM review_comparison_proofs WHERE project_id=?1 AND pull_number=q.value AND channel='hosted' AND state IN ('dirty','pending'))
 FROM json_each(?2) q`, project, string(body))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[int64]holdCandidates, len(queue))
	for rows.Next() {
		var number int64
		var c holdCandidates
		if err := rows.Scan(&number, &c.pause, &c.findings, &c.rounds[0], &c.rounds[1], &c.result[0], &c.result[1]); err != nil {
			return nil, err
		}
		result[number] = c
	}
	return result, rows.Err()
}
