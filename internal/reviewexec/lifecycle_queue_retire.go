package reviewexec

import (
	"context"
	"database/sql"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

// retireLifecycleQueued runs only after publishing through an authoritative
// comparison pin. It withdraws only queued intent; provider work is unchanged.
func (e *Engine) retireLifecycleQueued(ctx context.Context, tx *sql.Tx, project string, pull int64, state, head, observedAt string) ([]string, error) {
	observed, err := time.Parse(time.RFC3339Nano, observedAt)
	if err != nil {
		return nil, err
	}
	reason := "target_closed"
	if state == "merged" {
		reason = "target_merged"
	}
	where := ""
	args := []any{project, pull, observed.UTC().Format(time.RFC3339Nano)}
	if state == "open" {
		reason = "target_superseded"
		// Do not touch requests created near or after the observation, or
		// explicit requests bound by a person's comparison approval.
		args[2] = observed.Add(-30 * time.Second).UTC().Format(time.RFC3339Nano)
		where = " AND head_sha<>?"
		args = append(args, head)
	} else if state != "closed" && state != "merged" {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM review_operations
 WHERE project_id=? AND pull_number=? AND state='queued' AND attempt_id='' AND julianday(created_at)<julianday(?)`+where+` ORDER BY id LIMIT 32`, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	retired := make([]string, 0, len(ids))
	scope := core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}
	for _, id := range ids {
		o, err := readOperationWithWait(ctx, tx, project, id)
		if err != nil {
			return nil, err
		}
		if state == "open" {
			selection, err := automaticOperationSelection(ctx, tx, o)
			if err != nil {
				return nil, err
			}
			if selection == "" {
				continue
			}
		}
		if _, err = e.applyQueuedOperationControl(ctx, tx, scope, o, "cancel", reason); err != nil {
			return nil, err
		}
		retired = append(retired, id)
	}
	return retired, nil
}
