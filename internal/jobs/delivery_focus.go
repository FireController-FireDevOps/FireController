package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

type deliveryWait struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Label  string `json:"label"`
}

// Resolve names even when the prerequisite or person is outside the page.
// Only the selected blocked jobs participate. No command IDs, hosts or free
// text are needed to draw the links.
func readDeliveryWaits(ctx context.Context, tx *sql.Tx, project string, jobs []deliveryJob) error {
	byID := make(map[string]*deliveryJob)
	var ids []string
	for i := range jobs {
		if jobs[i].Status == "blocked" {
			byID[jobs[i].ID] = &jobs[i]
			ids = append(ids, jobs[i].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.job_id,b.kind,b.target_job,b.target_worker,b.target_pull,coalesce(j.title,''),coalesce(w.name,'')
 FROM job_typed_blockers b
 LEFT JOIN jobs j ON j.project_id=b.project_id AND j.id=b.target_job
 LEFT JOIN workers w ON w.project_id=b.project_id AND w.id=b.target_worker
 WHERE b.project_id=? AND b.job_id IN (SELECT value FROM json_each(?))
 ORDER BY b.job_id,b.id LIMIT ?`, project, string(raw), len(ids)*jobblocker.MaxReadableEntries+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var jobID, kind, job, worker, title, name string
		var pull int
		if err := rows.Scan(&jobID, &kind, &job, &worker, &pull, &title, &name); err != nil {
			return err
		}
		item := byID[jobID]
		if len(item.Waits) >= jobblocker.MaxReadableEntries {
			return core.Fail("storage_unavailable", "Stored job blockers are unavailable.", http.StatusInternalServerError)
		}
		wait := deliveryWait{Kind: kind}
		switch kind {
		case jobblocker.Job, jobblocker.Changed:
			wait.Target, wait.Label = job, title
		case jobblocker.Person, jobblocker.Codex:
			wait.Target, wait.Label = worker, name
		case jobblocker.PRMerged, jobblocker.CI:
			wait.Target = strconv.Itoa(pull)
		}
		item.Waits = append(item.Waits, wait)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Text alone is the default Other waits group.
	for _, item := range byID {
		if len(item.Waits) == 1 && item.Waits[0].Kind == jobblocker.Text {
			item.Waits = nil
		}
	}
	return nil
}

type deliveryQuestion struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Title    string `json:"title"`
}

type deliveryQuestions struct {
	Total int64              `json:"needs_answer_count"`
	Count int64              `json:"project_count"`
	Items []deliveryQuestion `json:"items"`
}

// Use the same ownership rule and order as Inbox. Count before limiting so
// other projects and the inbox page limit cannot hide this project's work.
func readDeliveryQuestions(ctx context.Context, tx *sql.Tx, project, user string, out *deliveryQuestions) error {
	rows, err := tx.QueryContext(ctx, `SELECT q.id,q.question,j.title,count(*) OVER ()
 FROM job_questions q JOIN jobs j ON j.project_id=q.project_id AND j.id=q.job_id
 WHERE q.project_id=?1 AND q.state='open' AND `+questionIsForSQL("q", "?2")+`
 ORDER BY q.updated_at,q.id LIMIT 3`, project, user)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item deliveryQuestion
		if err := rows.Scan(&item.ID, &item.Question, &item.Title, &out.Count); err != nil {
			return err
		}
		out.Items = append(out.Items, item)
	}
	return rows.Err()
}
