package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/joblog"
)

// logTextBytes is how much of each text one history entry shows.
const logTextBytes = 2000

// jobLogEntry is one dated entry in a job's history. Kind says how to read it:
// see docs/job-history.md.
type jobLogEntry struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	CreatedAt string `json:"created_at"`
	// WorkerID wrote the entry, or is the worker FireController writes about.
	WorkerID string `json:"worker_id"`
	// UserName is set when the user wrote it.
	UserName  string   `json:"user_name"`
	Body      string   `json:"body"`
	Detail    string   `json:"detail"`
	Evidence  []string `json:"evidence"`
	Truncated bool     `json:"truncated"`
}

type jobLogPage struct {
	Items   []jobLogEntry `json:"items"`
	Cursor  string        `json:"cursor,omitempty"`
	HasMore bool          `json:"has_more"`
}

// momentOf pads the stored time in a column. Stored times drop trailing zeros, so
// they don't sort as text until they are padded.
func momentOf(column string) string {
	return `substr(` + column + `,1,19)||'.'||substr(CASE WHEN substr(` + column + `,20,1)='.' THEN rtrim(substr(` + column + `,21),'Z') ELSE '' END||'000000000',1,9)||'Z'`
}

// jobLogQuery reads one history from the tables that already hold its parts,
// so jobs from before job_log show theirs too.
var jobLogQuery = `WITH entries(at,source,sequence,kind,worker_id,user_id,body,detail,evidence) AS (
	SELECT j.created_at,0,0,'created','','','',coalesce((SELECT value FROM metadata WHERE key='` + core.JobLogSinceKey + `' AND value>j.created_at),''),'[]' FROM jobs j WHERE j.project_id=?1 AND j.id=?2
	UNION ALL SELECT created_at,1,sequence,'update',worker_id,'',summary,next,evidence_json FROM job_progress_history WHERE project_id=?1 AND job_id=?2 AND (summary<>'' OR next<>'')
	UNION ALL SELECT created_at,2,sequence,kind,worker_id,'',body,detail,'[]' FROM job_log WHERE project_id=?1 AND job_id=?2
	UNION ALL SELECT created_at,3,rowid,'question',worker_id,'',question,held_step,'[]' FROM job_questions WHERE project_id=?1 AND job_id=?2
	UNION ALL SELECT r.created_at,4,r.sequence,CASE r.writer WHEN 'user' THEN 'answer' ELSE 'question_reply' END,r.worker_id,r.user_id,r.body,q.question,'[]'
		FROM job_questions q JOIN job_question_replies r ON r.project_id=q.project_id AND r.question_id=q.id WHERE q.project_id=?1 AND q.job_id=?2
	UNION ALL SELECT updated_at,5,rowid,'question_withdrawn',worker_id,'',withdraw_reason,question,'[]' FROM job_questions WHERE project_id=?1 AND job_id=?2 AND state='withdrawn'
), ordered AS (SELECT ` + momentOf("at") + ` AS moment,* FROM entries)
SELECT o.moment,o.source,o.sequence,o.kind,o.worker_id,coalesce(u.name,''),o.body,o.detail,o.evidence FROM ordered o LEFT JOIN users u ON u.id=o.user_id
WHERE ?3='' OR (o.moment,o.source,o.sequence)<(?3,?4,?5) ORDER BY o.moment DESC,o.source DESC,o.sequence DESC LIMIT ?6`

type logPosition struct {
	Moment   string
	Source   int
	Sequence int64
}

func getJobLog(store *core.Store) http.HandlerFunc {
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
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		id := r.PathValue("job_id")
		filter := "job-log:" + scope.ProjectID + ":" + id
		after, err := store.ParseCursor(scope, filter, r.URL.Query().Get("cursor"))
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var from logPosition
		if after != "" && json.Unmarshal([]byte(after), &from) != nil {
			core.WriteError(w, core.Fail("invalid_cursor", "Use a cursor from this job's history.", http.StatusBadRequest))
			return
		}
		page := jobLogPage{Items: []jobLogEntry{}}
		var last logPosition
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := readJob(ctx, tx, scope.ProjectID, id); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, jobLogQuery, scope.ProjectID, id, from.Moment, from.Source, from.Sequence, limit+1)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				if len(page.Items) == limit {
					page.HasMore = true
					break
				}
				var entry jobLogEntry
				var evidence string
				if err := rows.Scan(&entry.CreatedAt, &last.Source, &last.Sequence, &entry.Kind, &entry.WorkerID, &entry.UserName, &entry.Body, &entry.Detail, &evidence); err != nil {
					return err
				}
				if json.Unmarshal([]byte(evidence), &entry.Evidence) != nil || entry.Evidence == nil {
					return progressUnavailable()
				}
				last.Moment = entry.CreatedAt
				entry.ID = strconv.Itoa(last.Source) + "-" + strconv.FormatInt(last.Sequence, 10)
				var cutBody, cutDetail bool
				entry.Body, cutBody = statusPrefix(entry.Body, logTextBytes)
				entry.Detail, cutDetail = statusPrefix(entry.Detail, logTextBytes)
				entry.Truncated = cutBody || cutDetail
				page.Items = append(page.Items, entry)
			}
			return rows.Err()
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if page.HasMore {
			position, _ := json.Marshal(last)
			page.Cursor = store.Cursor(scope, filter, string(position))
		}
		core.WriteJSON(w, http.StatusOK, page)
	}
}

func appendLog(ctx context.Context, tx *sql.Tx, scope core.Scope, j job, entries []joblog.Entry) error {
	return joblog.Append(ctx, tx, joblog.Job{Project: j.ProjectID, ID: j.ID, Revision: j.Revision}, scope.PrincipalID, scope.WorkerID, j.UpdatedAt, entries...)
}

// movesLogged names what an edit did to the job's state, assignee and waits. A
// question's own wait is left out, because the question is already an entry.
func movesLogged(current, next job, req editRequest, before, after []jobblocker.Entry, resolution *jobblocker.Resolution) []joblog.Entry {
	var entries []joblog.Entry
	if next.WorkerID != current.WorkerID {
		entries = append(entries, joblog.Entry{Kind: joblog.Assigned, Detail: next.WorkerID})
	}
	known := map[string]bool{}
	for _, wait := range before {
		known[wait.ID] = true
	}
	for _, wait := range after {
		if !known[wait.ID] && req.question == nil {
			entries = append(entries, joblog.Entry{Kind: joblog.WaitAdded, Body: waitText(wait)})
		}
	}
	if resolution != nil && req.question == nil {
		reason := resolution.Evidence
		if reason == "" {
			reason = resolution.Outcome
		}
		entries = append(entries, joblog.Entry{Kind: joblog.WaitCleared, Body: waitText(resolution.Blocker), Detail: reason})
	}
	// A wait that starts or ends moves the status by itself; that is not news.
	// A drop has an entry of its own.
	if req.Dropped == nil && next.Status != current.Status && (req.Status != nil || next.Status == "completed" || next.Status == "parked") {
		entries = append(entries, joblog.Entry{Kind: joblog.Status, Body: next.Status})
	}
	return entries
}

func waitText(wait jobblocker.Entry) string {
	switch wait.Kind {
	case jobblocker.Changed:
		return "Job " + wait.JobID + " to change after revision " + strconv.FormatInt(wait.SinceRevision, 10)
	case jobblocker.Job:
		return "Job " + wait.JobID
	case jobblocker.PRMerged:
		return "PR #" + strconv.FormatInt(wait.PullNumber, 10) + " to merge"
	case jobblocker.CI:
		return "Required CI on PR #" + strconv.FormatInt(wait.PullNumber, 10)
	case jobblocker.Date:
		return "Until " + wait.Until
	case jobblocker.Codex:
		return "Codex usage for " + wait.WorkerID
	case jobblocker.Idea:
		return "Idea"
	case jobblocker.Command:
		return "Command " + wait.CommandID + " on " + wait.Host + ": " + wait.Text
	}
	return wait.Text
}
