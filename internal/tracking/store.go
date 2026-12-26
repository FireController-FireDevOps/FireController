package tracking

import (
	"context"
	"database/sql"
	"errors"
)

const integerPositionColumn = `CASE WHEN typeof(position)='integer' THEN position END`
const integerRevisionColumn = `CASE WHEN typeof(revision)='integer' THEN revision END`

func readItem(ctx context.Context, tx *sql.Tx, project, key string) (Item, bool, error) {
	var status string
	var milestone, parent sql.NullString
	var position, revision sql.NullInt64
	var raw sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT status,milestone_key,parent_key,`+integerPositionColumn+`,`+integerRevisionColumn+`,`+recordColumn+` FROM tracking_items WHERE project_id=? AND key=?`, project, key).Scan(&status, &milestone, &parent, &position, &revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, false, nil
	}
	if err != nil {
		return Item{}, false, err
	}
	if !raw.Valid || !position.Valid || !revision.Valid {
		return Item{}, false, unavailable()
	}
	item, err := decodeItem(raw.String)
	if err != nil {
		return Item{}, false, err
	}
	if item.ProjectID != project || item.Key != key || item.Status != status || item.Milestone != milestone.String || item.Parent != parent.String || item.Position != position.Int64 || item.Revision != revision.Int64 || milestone.Valid && milestone.String == "" || parent.Valid && parent.String == "" {
		return Item{}, false, unavailable()
	}
	return item, true, nil
}

func readMilestone(ctx context.Context, tx *sql.Tx, project, key string) (Milestone, bool, error) {
	var state string
	var revision sql.NullInt64
	var raw sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT state,`+integerRevisionColumn+`,`+recordColumn+` FROM tracking_milestones WHERE project_id=? AND key=?`, project, key).Scan(&state, &revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Milestone{}, false, nil
	}
	if err != nil {
		return Milestone{}, false, err
	}
	if !raw.Valid || !revision.Valid {
		return Milestone{}, false, unavailable()
	}
	m, err := decodeMilestone(raw.String)
	if err != nil {
		return Milestone{}, false, err
	}
	if m.ProjectID != project || m.Key != key || m.State != state || m.Revision != revision.Int64 {
		return Milestone{}, false, unavailable()
	}
	return m, true, nil
}

func checkParentChain(ctx context.Context, tx *sql.Tx, project, key, parent string, height int) error {
	depth, err := parentChainDepth(ctx, tx, project, key, parent)
	if err == nil && depth+height > maxParentDepth {
		return invalid("Item nesting is limited to 32 levels.")
	}
	return err
}

func parentChainDepth(ctx context.Context, tx *sql.Tx, project, key, parent string) (int, error) {
	current := parent
	for depth := 0; ; depth++ {
		if current == key {
			return 0, invalid("An item cannot be its own ancestor.")
		}
		if depth >= maxParentDepth {
			return 0, invalid("Item nesting is limited to 32 levels.")
		}
		var next sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT parent_key FROM tracking_items WHERE project_id=? AND key=?`, project, current).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			if current == parent {
				return 0, invalid("Parent " + parent + " does not exist in this project; create it first.")
			}
			return 0, unavailable()
		}
		if err != nil {
			return 0, err
		}
		if !next.Valid {
			return depth + 1, nil
		}
		current = next.String
	}
}

const recordColumn = `CASE WHEN typeof(record_json)='text' AND length(CAST(record_json AS BLOB))<=65536 THEN record_json ELSE NULL END`
