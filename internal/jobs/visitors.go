package jobs

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Whether signed-out visitors may see a job. Whoever creates the job says so and
// can change it at any time; a job that nobody decided about is hidden. The
// publication's own switches still decide which pages exist. See
// docs/public-site.md.

// jobVisitorsHeader asks for show_visitors on a job read. Older clients refuse
// fields they don't know.
const jobVisitorsHeader = "X-FC-Job-Visitors"

func wantsJobVisitors(r *http.Request) bool { return r.Header.Get(jobVisitorsHeader) == "1" }

func shownToVisitors(ctx context.Context, q queryer, project, job string) (bool, error) {
	var shown bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_visitors WHERE project_id=? AND job_id=?)`, project, job).Scan(&shown)
	return shown, err
}

// setShownToVisitors reports whether it changed anything.
func setShownToVisitors(ctx context.Context, tx *sql.Tx, project, job string, show bool) (bool, error) {
	statement := `DELETE FROM job_visitors WHERE project_id=? AND job_id=?`
	if show {
		statement = `INSERT OR IGNORE INTO job_visitors(project_id,job_id) VALUES(?,?)`
	}
	result, err := tx.ExecContext(ctx, statement, project, job)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed > 0, err
}

type jobVisitorsRequest struct {
	ShowVisitors *bool `json:"show_visitors"`
}

// editJobVisitors is the button on a job's page. It takes no revision, because
// the job may be moving while a person hides it.
func editJobVisitors(store *core.Store, config registration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query")
		}
		var req jobVisitorsRequest
		if err == nil {
			err = core.ReadJSONLimit(w, r, &req, 1<<10)
		}
		if err == nil && req.ShowVisitors == nil {
			err = core.Fail("validation_failed", "Say whether visitors can see this job.", http.StatusBadRequest)
		}
		var key string
		if err == nil {
			key, err = core.IdempotencyKey(r, "idempotency_key_required")
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		jobID := r.PathValue("job_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{
			Operation: "jobs.visitors", Target: jobID, Key: key, Request: req,
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			current, err := readJob(ctx, tx, scope.ProjectID, jobID)
			if err != nil {
				return nil, err
			}
			return applyJobEdit(ctx, tx, scope, jobID, editRequest{ExpectedRevision: current.Revision, ShowVisitors: req.ShowVisitors}, config)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteNoticeReceipt(w, r, http.StatusOK, result)
	}
}
