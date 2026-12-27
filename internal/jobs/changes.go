package jobs

import (
	"cmp"
	"container/heap"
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
	// Size is small for a one-liner under Smaller changes. Sent only on request.
	Size string `json:"size,omitempty"`
}

// Changes lists the newest first. Truncated is set when older ones were left out.
type Changes struct {
	ProjectID string   `json:"project_id"`
	Days      int      `json:"days"`
	Items     []Change `json:"items"`
	Truncated bool     `json:"truncated,omitempty"`
}

// Store the active projection in the same transaction as the authored summary.
func storeChange(ctx context.Context, tx *sql.Tx, project, job string, revision int64, title, body, size, at string) error {
	if title == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM job_change_entries WHERE project_id=? AND job_id=?`, project, job)
		return err
	}
	// If the upgrade encountered a missing epoch, even a previously unseen
	// spelling may correct an older lost entry. Only a real clear resets that
	// uncertainty. Corrections never move the date or its certainty flag.
	// All active entries of a job share the epoch flag (also enforced during
	// backup validation), so read one PK-prefix row instead of scanning every
	// known-date entry to prove absence of an uncertain date.
	_, err := tx.ExecContext(ctx, `INSERT INTO job_change_entries
(project_id,job_id,title,body,first_revision,last_revision,original_at,at_is_latest_possible_start,size)
VALUES(?1,?2,?3,?4,?5,?5,?6,COALESCE((SELECT at_is_latest_possible_start FROM job_change_entries WHERE project_id=?1 AND job_id=?2 LIMIT 1),0),coalesce(nullif(?7,''),'big'))
ON CONFLICT(project_id,job_id,title) DO UPDATE SET body=excluded.body,last_revision=excluded.last_revision,size=coalesce(nullif(?7,''),size)`,
		project, job, title, body, revision, at, size)
	return err
}

// The two parts let SQLite seek job_change_entries_recent for each. Unreadable
// dates come too, so that the reader refuses them.
const changesSQL = `SELECT job_id,title,body,original_at,at_is_latest_possible_start,size,first_revision FROM job_change_entries WHERE project_id=?1 AND unixepoch(original_at) IS NULL
UNION ALL
SELECT job_id,title,body,original_at,at_is_latest_possible_start,size,first_revision FROM job_change_entries WHERE project_id=?1 AND unixepoch(original_at)>=unixepoch(?2)-1`

// Keep the job and revision tie breakers in the heap. Sorting full bodies
// in SQLite would buffer every candidate before the bounded read.
type datedChange struct {
	Change
	at            time.Time
	firstRevision int64
}

func changeOrder(a, b datedChange) int {
	if c := b.at.Compare(a.at); c != 0 {
		return c
	}
	if c := cmp.Compare(a.JobID, b.JobID); c != 0 {
		return c
	}
	return cmp.Compare(a.firstRevision, b.firstRevision)
}

// changeHeap has the least desirable retained row at its root.
type changeHeap []datedChange

func (h changeHeap) Len() int           { return len(h) }
func (h changeHeap) Less(i, j int) bool { return changeOrder(h[i], h[j]) > 0 }
func (h changeHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *changeHeap) Push(v any)        { *h = append(*h, v.(datedChange)) }
func (h *changeHeap) Pop() any {
	old := *h
	n := len(old) - 1
	v := old[n]
	old[n] = datedChange{}
	*h = old[:n]
	return v
}

func (h *changeHeap) retain(item datedChange, limit int) {
	if limit == 0 {
		*h = append(*h, item)
		return
	}
	if len(*h) < limit {
		heap.Push(h, item)
		return
	}
	if changeOrder(item, (*h)[0]) < 0 {
		(*h)[0] = item
		heap.Fix(h, 0)
	}
}

// ReadChanges lists active authored changes independently of prunable history.
// Time bounds are exact in Go, including fractional seconds and time offsets.
func ReadChanges(ctx context.Context, tx *sql.Tx, project string, since time.Time) ([]Change, error) {
	return readChanges(ctx, tx, project, since, 0)
}

// The HTTP response needs only one more row than the advertised maximum.
// Validate all candidates even if they are not among the retained newest rows.
func readChanges(ctx context.Context, tx *sql.Tx, project string, since time.Time, limit int) ([]Change, error) {
	rows, err := tx.QueryContext(ctx, changesSQL, project, since.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found changeHeap
	if limit > 0 {
		found = make(changeHeap, 0, limit)
	}
	for rows.Next() {
		var item datedChange
		var uncertain int
		if err = rows.Scan(&item.JobID, &item.Title, &item.Body, &item.At, &uncertain, &item.Size, &item.firstRevision); err != nil {
			return nil, err
		}
		if item.at, err = time.Parse(time.RFC3339Nano, item.At); err != nil || item.at.IsZero() ||
			!validPrimaryID(item.JobID) || item.Title == "" || !validSummary(item.Title, item.Body) ||
			(uncertain != 0 && uncertain != 1) || item.Size != changeBig && item.Size != changeSmall {
			return nil, summaryUnavailable()
		}
		item.AtIsLatestPossibleStart = uncertain == 1
		if !item.at.Before(since) {
			found.retain(item, limit)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(found, changeOrder)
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
		query, err := core.QueryKeys(r, "invalid_query", "days", "view")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if query.Has("view") && query.Get("view") != "headlines" {
			core.WriteError(w, core.Fail("invalid_query", "Use view=headlines for the Project page.", http.StatusBadRequest))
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
			out.Items, err = readChanges(ctx, tx, scope.ProjectID, time.Now().AddDate(0, 0, -out.Days), maxChanges+1)
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if len(out.Items) > maxChanges {
			out.Items, out.Truncated = out.Items[:maxChanges], true
		}
		if query.Get("view") == "headlines" {
			// Match the page exactly. Filter only after applying the ordinary
			// digest cap, or old changes could appear on Project alone.
			titles := out.Items[:0]
			for _, item := range out.Items {
				if item.Size == changeSmall {
					continue
				}
				item.Body = ""
				titles = append(titles, item)
				if len(titles) == 3 {
					break
				}
			}
			out.Items, out.Truncated = titles, false
		}
		if !wantsJobClosing(r) {
			for i := range out.Items {
				out.Items[i].Size = ""
			}
		}
		core.WriteJSON(w, http.StatusOK, out)
	}
}
