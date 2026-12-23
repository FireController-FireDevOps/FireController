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
	JobID string `json:"job_id"`
	Title string `json:"title"`
	Body  string `json:"body"`
	At    string `json:"at"`
}

// Changes lists the newest first. Truncated is set when older ones were left out.
type Changes struct {
	ProjectID string   `json:"project_id"`
	Days      int      `json:"days"`
	Items     []Change `json:"items"`
	Truncated bool     `json:"truncated,omitempty"`
}

const changesSQL = `SELECT h.job_id,h.revision,h.title,h.body,h.created_at FROM job_summary_history h
WHERE h.project_id=?1 AND h.job_id IN (SELECT r.job_id FROM job_summary_history r WHERE r.project_id=?1 AND r.created_at>=?2)
ORDER BY h.job_id,h.revision`

// ReadChanges reads the notes first written since a time. A job's summary holds
// only its latest note, so they come from its history: a new title is a new
// note, the same title corrects the text, and clearing withdraws them all.
// A gap in retained revisions can hide a clear, so do not reconstruct across it.
func ReadChanges(ctx context.Context, tx *sql.Tx, project string, since time.Time) ([]Change, error) {
	rows, err := tx.QueryContext(ctx, changesSQL, project, since.UTC().Format("2006-01-02T15:04:05"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type dated struct {
		Change
		at time.Time
	}
	var found []dated
	first := 0 // where the current job's notes start
	job := ""
	var previousRevision int64
	titles := make(map[string]int) // current job's retained title → absolute slice index
	for rows.Next() {
		var item dated
		var revision int64
		if err = rows.Scan(&item.JobID, &revision, &item.Title, &item.Body, &item.At); err != nil {
			return nil, err
		}
		if item.at, err = time.Parse(time.RFC3339Nano, item.At); err != nil {
			return nil, summaryUnavailable()
		}
		if revision < 1 {
			return nil, summaryUnavailable()
		}
		if item.JobID != job {
			job, first = item.JobID, len(found)
			titles = make(map[string]int)
		} else if revision != previousRevision+1 {
			// Retention may preserve the first revision or a publication pin
			// while pruning an intervening clear. Older entries are no longer
			// known to be live, and a repeated title may be a new note.
			clear(found[first:])
			found = found[:first]
			titles = make(map[string]int)
		}
		previousRevision = revision
		if item.Title == "" {
			clear(found[first:])
			found = found[:first]
			titles = make(map[string]int)
			continue
		}
		if i, ok := titles[item.Title]; ok {
			found[i].Body = item.Body
			continue
		}
		titles[item.Title] = len(found)
		found = append(found, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	found = slices.DeleteFunc(found, func(d dated) bool { return d.at.Before(since) })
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
