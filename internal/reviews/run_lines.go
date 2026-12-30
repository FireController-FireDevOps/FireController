package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
)

// attachRunLines shows the lines each native round of one PR reviewed: GitHub's
// size for the round's exact head and base, from the PR's kept history. A round
// without that history stays blank. Never substitute the PR's current size.
func attachRunLines(ctx context.Context, tx *sql.Tx, project string, number int64, items []RunSummary) error {
	type comparison struct{ head, base string }
	runs := make(map[string][]*RunSummary)
	ids := make([]string, 0, len(items))
	for i := range items {
		run := &items[i]
		if run.Source == nativeSource && run.PullNumber == number && (run.Channel == "cli" || run.Channel == "hosted") {
			ids = append(ids, run.SourceRunID)
			runs[run.SourceRunID] = append(runs[run.SourceRunID], run)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var available bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*)=2 FROM sqlite_schema WHERE type='table'
		AND name IN ('review_execution_evidence','review_execution_attempts')`).Scan(&available); err != nil || !available {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT e.id,json_extract(a.anchor_json,'$.candidate_sha'),json_extract(a.anchor_json,'$.base_sha')
		FROM json_each(?) selected CROSS JOIN review_execution_evidence e ON e.id=selected.value AND e.project_id=?
		CROSS JOIN review_execution_attempts a ON a.id=e.attempt_id AND a.project_id=e.project_id
		WHERE json_extract(a.anchor_json,'$.pull_number')=?
		AND json_type(a.anchor_json,'$.candidate_sha')='text' AND json_type(a.anchor_json,'$.base_sha')='text'`, mustJSON(ids), project, number)
	if err != nil {
		return err
	}
	defer rows.Close()
	compared := make(map[comparison][]*RunSummary)
	heads := make([]string, 0, len(ids))
	for rows.Next() {
		var id string
		var c comparison
		if err := rows.Scan(&id, &c.head, &c.base); err != nil {
			return err
		}
		for _, run := range runs[id] {
			if run.HeadSHA == c.head {
				compared[c] = append(compared[c], run)
				heads = append(heads, c.head)
			}
		}
	}
	if err := rows.Err(); err != nil || len(heads) == 0 {
		return err
	}
	// Find the newest version of each comparison first: its metadata sits behind
	// the row's larger columns, so read it for those few versions only.
	sizes, err := tx.QueryContext(ctx, `SELECT v.head_sha,v.base_sha,json_extract(v.metadata_json,'$.diff')
		FROM (SELECT max(version_revision) AS revision FROM review_pull_versions
			WHERE project_id=?1 AND number=?2 AND head_sha IN (SELECT value FROM json_each(?3)) GROUP BY head_sha,base_sha) newest
		CROSS JOIN review_pull_versions v ON v.project_id=?1 AND v.number=?2 AND v.version_revision=newest.revision
		WHERE json_type(v.metadata_json,'$.diff')='object'`, project, number, mustJSON(heads))
	if err != nil {
		return err
	}
	defer sizes.Close()
	for sizes.Next() {
		var c comparison
		var raw string
		if err := sizes.Scan(&c.head, &c.base, &raw); err != nil {
			return err
		}
		var diff PullDiff
		if json.Unmarshal([]byte(raw), &diff) != nil {
			return historyInconsistent()
		}
		for _, run := range compared[c] {
			run.Lines = &RunLines{Additions: diff.Additions, Deletions: diff.Deletions}
		}
	}
	return sizes.Err()
}
