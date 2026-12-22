package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
)

// attachRunFiles shows the round's bound checkpoint count where available:
// CLI reviewed files, or Hosted's materialized comparison count. Before any
// CLI checkpoint exists, use the exact native capture's reviewed-file count.
// Never substitute the current PR's file count for a stored review round.
func attachRunFiles(ctx context.Context, tx *sql.Tx, project string, groups ...[]RunSummary) error {
	runs := make(map[string][]*RunSummary)
	ids := make([]string, 0)
	for _, group := range groups {
		for i := range group {
			run := &group[i]
			if run.Source != nativeSource || (run.Channel != "cli" && run.Channel != "hosted") {
				continue
			}
			if _, seen := runs[run.SourceRunID]; !seen {
				ids = append(ids, run.SourceRunID)
			}
			runs[run.SourceRunID] = append(runs[run.SourceRunID], run)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	selected, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	var available bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='review_checkpoint_publications' AND type='table')").Scan(&available); err != nil {
		return err
	}
	if available {
		if err := attachCheckpointRunFiles(ctx, tx, project, string(selected), runs); err != nil {
			return err
		}
	}
	var missing []string
	for _, id := range ids {
		for _, run := range runs[id] {
			if run.Channel == "cli" && run.Files == nil {
				missing = append(missing, id)
				break
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	selected, err = json.Marshal(missing)
	if err != nil {
		return err
	}
	return attachCLICaptureRunFiles(ctx, tx, project, string(selected), runs)
}

func attachCheckpointRunFiles(ctx context.Context, tx *sql.Tx, project, selected string, runs map[string][]*RunSummary) error {
	// CROSS JOIN keeps the listed runs first, here and below; the planner
	// otherwise walks every stored publication of the project.
	rows, err := tx.QueryContext(ctx, `SELECT c.evidence_id,json_extract(c.body_json,'$.payload.pull_number'),json_extract(c.body_json,'$.payload.channel'),
		json_extract(c.body_json,'$.payload.head_sha'),json_extract(c.body_json,'$.payload.files')
		FROM json_each(?) selected CROSS JOIN review_checkpoint_publications c ON c.project_id=? AND c.evidence_id=selected.value
		WHERE json_type(c.body_json,'$.payload.files')='integer'`, selected, project)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, channel, head string
		var number, files int64
		if err := rows.Scan(&id, &number, &channel, &head, &files); err != nil {
			return err
		}
		if files < 0 {
			continue
		}
		for _, run := range runs[id] {
			if run.PullNumber == number && run.Channel == channel && run.HeadSHA == head {
				count := files
				run.Files = &count
			}
		}
	}
	return rows.Err()
}

func attachCLICaptureRunFiles(ctx context.Context, tx *sql.Tx, project, selected string, runs map[string][]*RunSummary) error {
	var available bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*)=3 FROM sqlite_schema WHERE type='table'
		AND name IN ('review_execution_evidence','review_operations','review_execution_attempts')`).Scan(&available); err != nil || !available {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT e.id,o.pull_number,o.head_sha,
			json_array_length(e.body_json,'$.capture.review.ReviewedFiles')
		FROM json_each(?) selected CROSS JOIN review_execution_evidence e ON e.id=selected.value AND e.project_id=?
		CROSS JOIN review_operations o ON o.id=e.operation_id AND o.project_id=e.project_id AND o.channel='cli'
		CROSS JOIN review_execution_attempts a ON a.id=e.attempt_id AND a.operation_id=o.id AND a.project_id=e.project_id
		WHERE json_extract(e.body_json,'$.id')=e.id AND json_extract(e.body_json,'$.project_id')=e.project_id
		AND json_extract(e.body_json,'$.operation_id')=o.id AND json_extract(e.body_json,'$.attempt_id')=a.id
		AND json_extract(e.body_json,'$.anchor.pull_number')=o.pull_number AND json_extract(e.body_json,'$.anchor.head_sha')=o.head_sha
		AND json_extract(e.body_json,'$.capture.expected_anchor.pull_number')=o.pull_number
		AND json_extract(e.body_json,'$.capture.expected_anchor.head_sha')=o.head_sha
		AND json_extract(e.body_json,'$.capture.hosted') IS NULL
		AND json_type(e.body_json,'$.capture.review.ReviewedFiles')='array'`, selected, project)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, head string
		var number, count int64
		if err := rows.Scan(&id, &number, &head, &count); err != nil {
			return err
		}
		if count < 1 || count > 10000 {
			continue // Empty/unavailable inventories do not prove a count of zero.
		}
		for _, run := range runs[id] {
			if run.Files == nil && run.Channel == "cli" && run.PullNumber == number && run.HeadSHA == head {
				files := count
				run.Files = &files
			}
		}
	}
	return rows.Err()
}
