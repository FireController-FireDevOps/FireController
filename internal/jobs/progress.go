package jobs

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const maxProgressHistory = 4 << 20
const maxCurrentChecklist = 128 << 10

type updateRequest struct {
	ExpectedJobRevision int64    `json:"expected_job_revision"`
	Body                string   `json:"body"`
	Evidence            []string `json:"evidence"`
}
type fullUpdate struct {
	ID          string   `json:"id"`
	ProjectID   string   `json:"project_id"`
	JobID       string   `json:"job_id"`
	JobRevision int64    `json:"job_revision"`
	Sequence    int64    `json:"sequence"`
	ActorID     string   `json:"actor_id"`
	WorkerID    string   `json:"worker_id"`
	Body        string   `json:"body"`
	Evidence    []string `json:"evidence"`
	CreatedAt   string   `json:"created_at"`
}

func validateUpdate(req updateRequest) error {
	if req.ExpectedJobRevision < 1 {
		return core.Fail("invalid_revision", "expected_job_revision must be positive.", 400)
	}
	if !validCheckpointText(req.Body, 8<<10, true) || len(req.Evidence) > 10 {
		return core.Fail("validation_failed", "Use a nonblank body up to 8192 bytes and at most ten evidence references.", 400)
	}
	size := len(req.Body)
	for _, ref := range req.Evidence {
		if !validCheckpointText(ref, 1024, true) {
			return core.Fail("validation_failed", "Each evidence reference must be nonblank text up to 1024 bytes.", 400)
		}
		size += len(ref)
	}
	if size > 16<<10 {
		return core.Fail("validation_failed", "Update content exceeds 16384 bytes.", 400)
	}
	return nil
}
func updateHistory(store *core.Store) http.HandlerFunc {
	const query = `SELECT id,project_id,job_id,job_revision,sequence,actor_id,worker_id,body,evidence_json,created_at FROM job_updates WHERE project_id=? AND job_id=?`
	return jobRecordHistory(store, "job-updates", "sequence", query, func(rows *sql.Rows, item *fullUpdate, _ int64) (int64, error) {
		var evidence string
		if err := rows.Scan(&item.ID, &item.ProjectID, &item.JobID, &item.JobRevision, &item.Sequence, &item.ActorID, &item.WorkerID, &item.Body, &evidence, &item.CreatedAt); err != nil {
			return 0, err
		}
		if strictjson.Decode([]byte(evidence), &item.Evidence) != nil || item.Evidence == nil || validateUpdate(updateRequest{ExpectedJobRevision: item.JobRevision, Body: item.Body, Evidence: item.Evidence}) != nil {
			return 0, core.Fail("storage_unavailable", "Stored job update is unavailable.", http.StatusInternalServerError)
		}
		return item.Sequence, nil
	})
}
func progressCursor(store *core.Store, scope core.Scope, filter string, r *http.Request) (int64, error) {
	value, err := store.ParseCursor(scope, filter, r.URL.Query().Get("cursor"))
	if err != nil {
		return 0, err
	}
	if value == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != value {
		return 0, core.Fail("validation_failed", "Use a cursor from this progress history.", 400)
	}
	return n, nil
}
func writeProgressJSON(w http.ResponseWriter, value any, limit int) {
	data, err := json.Marshal(value)
	if err != nil {
		core.WriteError(w, core.Fail("internal_error", "The job progress response is unavailable.", 500))
		return
	}
	if len(data)+1 > limit {
		core.WriteError(w, core.Fail("response_too_large", "The progress response exceeds its encoded limit; request a smaller history page.", 413))
		return
	}
	core.WriteJSON(w, http.StatusOK, json.RawMessage(data))
}
