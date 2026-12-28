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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, checkRoundCandidates(ctx, tx, project, string(body), result)
}

// Read the two history entries and the taper flag for every configured lane
// together. Only clear a candidate after the ordinary validator succeeds.
// Missing controls, damage and pending grants all keep the detailed path.
func checkRoundCandidates(ctx context.Context, tx *sql.Tx, project, queue string, candidates map[int64]holdCandidates) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+roundColumns+`,
 (SELECT g.body_json FROM review_round_changes g WHERE g.project_id=r.project_id AND g.pull_number=r.pull_number AND g.channel=r.channel AND g.revision=r.grant_revision AND g.epoch=r.epoch),
 (SELECT l.body_json FROM review_round_changes l WHERE l.project_id=r.project_id AND l.pull_number=r.pull_number AND l.channel=r.channel AND l.revision=r.revision AND l.epoch=r.epoch),
 EXISTS(SELECT 1 FROM review_round_changes t WHERE t.project_id=r.project_id AND t.pull_number=r.pull_number AND t.channel=r.channel AND t.epoch=r.epoch AND t.action='taper' AND t.revision<=r.revision)
 FROM review_round_controls r WHERE r.project_id=? AND r.pull_number IN (SELECT value FROM json_each(?))
 AND NOT EXISTS(SELECT 1 FROM review_round_operation_bindings b
 WHERE b.project_id=r.project_id AND b.pull_number=r.pull_number AND b.channel=r.channel AND b.epoch=r.epoch
 AND NOT EXISTS(SELECT 1 FROM review_round_completions c WHERE c.operation_id=b.operation_id)
 AND EXISTS(SELECT 1 FROM review_operations o WHERE o.id=b.operation_id AND o.state IN `+roundPendingStates+`))`, project, queue)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var grant, latest string
		var c roundRecord
		if err := scanRoundValues(rows, append(c.scanDestinations(), &grant, &latest, &c.taperSet)...); err != nil {
			if damaged, _ := damagedRecord(ctx, err); damaged {
				continue
			}
			return err
		}
		candidate, ok := candidates[c.PullNumber]
		if !ok || c.ProjectID != project || !roundScope(project, c.PullNumber, c.Channel) {
			continue
		}
		c.Configured = true
		c.external = roundSchemaVersion >= 6
		if _, err := validateRoundRecord(c, project, c.PullNumber, c.Channel, roundSchemaVersion, grant, latest); err != nil {
			continue
		}
		for i, channel := range holdChannels {
			if c.Channel == channel {
				candidate.rounds[i] = false
			}
		}
		candidates[c.PullNumber] = candidate
	}
	return rows.Err()
}
