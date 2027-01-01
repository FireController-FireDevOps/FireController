package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type recordPage[T any] struct {
	Items   []T    `json:"items"`
	Cursor  string `json:"cursor,omitempty"`
	HasMore bool   `json:"has_more"`
}

// The cursor and the query must use the same scope and descending column.
// Only the handler supplies the column (revision or sequence).
type historyWindow struct {
	store              *core.Store
	cursorScope        core.Scope
	project            string
	id, column, filter string
	limit              int
	before             int64
}

func historyBounds(store *core.Store, scope core.Scope, r *http.Request, id, name, column string) (historyWindow, error) {
	limit, err := core.PageLimit(r)
	if err != nil {
		return historyWindow{}, err
	}
	// Summary cursors have always bounded long project IDs. SQL still
	// needs the original project ID, including for those summaries.
	cursorScope := scope
	if name == "job-summary" {
		cursorScope = boundedJobsCursorScope(scope)
	}
	filter := name + ":" + cursorScope.ProjectID + ":" + id + ":" + column + "-desc"
	before, err := progressCursor(store, cursorScope, filter, r)
	return historyWindow{store: store, cursorScope: cursorScope, project: scope.ProjectID, id: id, column: column, filter: filter, limit: limit, before: before}, err
}

func readRecordPage[T any](ctx context.Context, tx *sql.Tx, window historyWindow, query string, scan func(*sql.Rows, *T) (int64, error)) (recordPage[T], error) {
	var page recordPage[T]
	args := []any{window.project, window.id}
	if window.before > 0 {
		query += " AND " + window.column + "<?"
		args = append(args, window.before)
	}
	query += " ORDER BY " + window.column + " DESC LIMIT ?"
	rows, err := tx.QueryContext(ctx, query, append(args, window.limit+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	page.Items = make([]T, 0, window.limit)
	var last int64
	for rows.Next() {
		// The extra row belongs to the next page. Do not scan or validate it here.
		if len(page.Items) == window.limit {
			page.HasMore = true
			break
		}
		var entry T
		last, err = scan(rows, &entry)
		if err != nil {
			return recordPage[T]{}, err
		}
		page.Items = append(page.Items, entry)
	}
	if err := rows.Err(); err != nil {
		return recordPage[T]{}, err
	}
	if page.HasMore {
		page.Cursor = window.store.Cursor(window.cursorScope, window.filter, strconv.FormatInt(last, 10))
	}
	return page, nil
}

func jobRecordHistory[T any](store *core.Store, name, column, query string, scan func(*sql.Rows, *T, int64) (int64, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err = core.QueryKeys(r, "invalid_query", "limit", "cursor"); err != nil {
			core.WriteError(w, err)
			return
		}
		id := r.PathValue("job_id")
		window, err := historyBounds(store, scope, r, id, name, column)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var result recordPage[T]
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			current, err := readJob(ctx, tx, scope.ProjectID, id)
			if err != nil {
				return err
			}
			result, err = readRecordPage(ctx, tx, window, query, func(rows *sql.Rows, item *T) (int64, error) {
				return scan(rows, item, current.Revision)
			})
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		writeProgressJSON(w, result, maxProgressHistory)
	}
}
