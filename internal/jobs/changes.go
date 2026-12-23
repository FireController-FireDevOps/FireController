package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	defaultChangeDays = 14
	maxChangeDays     = 30
	maxChanges        = 300
)

// Change is one note about what a job changed, dated by when it was written.
type Change struct {
	JobID                   string `json:"job_id"`
	Title                   string `json:"title"`
	Body                    string `json:"body"`
	At                      string `json:"at"`
	AtIsLatestPossibleStart bool   `json:"at_is_latest_possible_start,omitempty"`
}

// Changes lists the newest first. Truncated is set when older ones were left out.
type Changes struct {
	ProjectID string   `json:"project_id"`
	Days      int      `json:"days"`
	Items     []Change `json:"items"`
	Truncated bool     `json:"truncated,omitempty"`
}

// Store the active projection in the same transaction as the authored summary.
func storeChange(ctx context.Context, tx *sql.Tx, project, job string, revision int64, title, body, at string) error {
	if title == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM job_change_entries WHERE project_id=? AND job_id=?`, project, job)
		return err
	}
	// If the upgrade encountered a missing epoch, even a previously unseen
	// spelling may correct an older lost entry. Only a real clear resets that
	// uncertainty. Corrections never move the date or its certainty flag.
	_, err := tx.ExecContext(ctx, `INSERT INTO job_change_entries
(project_id,job_id,title,body,first_revision,last_revision,original_at,at_is_latest_possible_start)
VALUES(?1,?2,?3,?4,?5,?5,?6,EXISTS(SELECT 1 FROM job_change_entries WHERE project_id=?1 AND job_id=?2 AND at_is_latest_possible_start=1))
ON CONFLICT(project_id,job_id,title) DO UPDATE SET body=excluded.body,last_revision=excluded.last_revision`,
		project, job, title, body, revision, at)
	return err
}

const changesSQL = `SELECT job_id,title,body,original_at,at_is_latest_possible_start FROM job_change_entries
WHERE project_id=?1 AND (unixepoch(original_at) IS NULL OR unixepoch(original_at)>=unixepoch(?2)-1)
ORDER BY job_id,first_revision`

// ReadChanges lists active authored changes independently of prunable history.
// Time bounds are exact in Go, including fractional seconds and time offsets.
func ReadChanges(ctx context.Context, tx *sql.Tx, project string, since time.Time) ([]Change, error) {
	rows, err := tx.QueryContext(ctx, changesSQL, project, since.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type dated struct {
		Change
		at time.Time
	}
	var found []dated
	for rows.Next() {
		var item dated
		var uncertain int
		if err = rows.Scan(&item.JobID, &item.Title, &item.Body, &item.At, &uncertain); err != nil {
			return nil, err
		}
		if item.at, err = time.Parse(time.RFC3339Nano, item.At); err != nil || item.at.IsZero() ||
			!validPrimaryID(item.JobID) || item.Title == "" || !validSummary(item.Title, item.Body) ||
			(uncertain != 0 && uncertain != 1) {
			return nil, summaryUnavailable()
		}
		item.AtIsLatestPossibleStart = uncertain == 1
		if !item.at.Before(since) {
			found = append(found, item)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(found, func(a, b dated) int { return b.at.Compare(a.at) })
	items := make([]Change, len(found))
	for i := range found {
		items[i] = found[i].Change
	}
	return items, nil
}

func listChanges(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, err := core.QueryKeys(r, "invalid_query", "days")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		out := Changes{ProjectID: scope.ProjectID, Days: defaultChangeDays}
		if query.Has("days") {
			if out.Days, err = strconv.Atoi(query.Get("days")); err != nil || out.Days < 1 || out.Days > maxChangeDays {
				core.WriteError(w, core.Fail("invalid_query", "Use days from 1 to 30.", http.StatusBadRequest))
				return
			}
		}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			out.Items, err = ReadChanges(ctx, tx, scope.ProjectID, time.Now().AddDate(0, 0, -out.Days))
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if len(out.Items) > maxChanges {
			out.Items, out.Truncated = out.Items[:maxChanges], true
		}
		core.WriteJSON(w, http.StatusOK, out)
	}
}
