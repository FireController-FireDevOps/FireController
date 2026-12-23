package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// How a job finishes: what done means, what was delivered, how that was
// checked, and an optional check by another worker. See docs/job-finish.md.
const (
	maxDoneWhenBytes   = 2000
	maxDeliveredBytes  = 4 << 10
	maxHowCheckedBytes = 2000
	maxCheckNoteBytes  = 2000
	maxApprovedBytes   = 1000
	// A job read carries the original "Done when" and the newest versions.
	doneWhenVersionsShown = 5

	checkMatches = "matches"
	checkDiffers = "differs"

	logDoneWhen     = "done_when"
	logCheckNeeded  = "check_needed"
	logCheckDropped = "check_dropped"
	logResult       = "result"
	logCheckMatches = "check_matches"
	logCheckDiffers = "check_differs"
	logApproved     = "approved"
)

// jobFinishHeader asks for finish on a job read. Older clients refuse fields
// they don't know, so it is only sent when asked for.
const jobFinishHeader = "X-FC-Job-Finish"

func wantsJobFinish(r *http.Request) bool { return r.Header.Get(jobFinishHeader) == "1" }

type jobResult struct {
	Delivered  string `json:"delivered"`
	HowChecked string `json:"how_checked"`
	WorkerID   string `json:"worker_id"`
	CreatedAt  string `json:"created_at"`
}

type jobCheck struct {
	Matches   bool   `json:"matches"`
	Note      string `json:"note"`
	WorkerID  string `json:"worker_id"`
	CreatedAt string `json:"created_at"`
}

type doneWhenVersion struct {
	Text      string `json:"text"`
	WorkerID  string `json:"worker_id"`
	CreatedAt string `json:"created_at"`
}

type jobFinish struct {
	DoneWhen   string     `json:"done_when"`
	NeedsCheck bool       `json:"needs_check"`
	Result     *jobResult `json:"result,omitempty"`
	Check      *jobCheck  `json:"check,omitempty"`
	// Versions are the original "Done when" and the newest ones, newest first.
	Versions []doneWhenVersion `json:"done_when_versions"`
	holderID string
	// approvedWork is what the user has said yes to and isn't finished.
	approvedWork string
}

// resultInput records the result on a job edit.
type resultInput struct {
	Delivered  string `json:"delivered"`
	HowChecked string `json:"how_checked,omitempty"`
}

// checkInput records another worker's check on a job edit.
type checkInput struct {
	Matches *bool  `json:"matches"`
	Note    string `json:"note"`
}

func (c *checkInput) passes() bool { return c != nil && c.Matches != nil && *c.Matches }

type logEntry struct{ kind, body, detail string }

func validateFinish(doneWhen, approvedWork *string, result *resultInput, check *checkInput) error {
	if doneWhen != nil && !validCheckpointText(*doneWhen, maxDoneWhenBytes, false) {
		return core.Fail("validation_failed", "done_when must be plain text of at most 2000 bytes.", http.StatusBadRequest)
	}
	if approvedWork != nil && !validCheckpointText(*approvedWork, maxApprovedBytes, false) {
		return core.Fail("validation_failed", "approved_work must be plain text of at most 1000 bytes.", http.StatusBadRequest)
	}
	if result != nil && (!validCheckpointText(result.Delivered, maxDeliveredBytes, true) || !validCheckpointText(result.HowChecked, maxHowCheckedBytes, false)) {
		return core.Fail("validation_failed", "result needs delivered, at most 4096 bytes, and can say how_checked, at most 2000 bytes.", http.StatusBadRequest)
	}
	if check != nil && (check.Matches == nil || !validCheckpointText(check.Note, maxCheckNoteBytes, true)) {
		return core.Fail("validation_failed", "check needs matches (true or false) and a note of at most 2000 bytes: what you compared, and what differs.", http.StatusBadRequest)
	}
	return nil
}

func readFinish(ctx context.Context, q queryer, project, id string) (jobFinish, error) {
	var f jobFinish
	var result jobResult
	var check jobCheck
	var state string
	err := q.QueryRowContext(ctx, `SELECT done_when,needs_check,delivered,how_checked,builder_id,holder_id,result_at,check_state,check_note,checker_id,check_at,approved_work
		FROM job_finish WHERE project_id=? AND job_id=?`, project, id).Scan(&f.DoneWhen, &f.NeedsCheck, &result.Delivered, &result.HowChecked, &result.WorkerID,
		&f.holderID, &result.CreatedAt, &state, &check.Note, &check.WorkerID, &check.CreatedAt, &f.approvedWork)
	if errors.Is(err, sql.ErrNoRows) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if result.Delivered != "" {
		f.Result = &result
	}
	if state != "" {
		check.Matches = state == checkMatches
		f.Check = &check
	}
	return f, nil
}

func storeFinish(ctx context.Context, tx *sql.Tx, project, id string, f jobFinish) error {
	var result jobResult
	var check jobCheck
	state := ""
	if f.Result != nil {
		result = *f.Result
	}
	if f.Check != nil {
		check, state = *f.Check, checkDiffers
		if check.Matches {
			state = checkMatches
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO job_finish(project_id,job_id,done_when,needs_check,delivered,how_checked,builder_id,holder_id,result_at,check_state,check_note,checker_id,check_at,approved_work)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, project, id, f.DoneWhen, f.NeedsCheck, result.Delivered, result.HowChecked, result.WorkerID, f.holderID, result.CreatedAt,
		state, check.Note, check.WorkerID, check.CreatedAt, f.approvedWork)
	return err
}

func appendLog(ctx context.Context, tx *sql.Tx, scope core.Scope, j job, entries []logEntry) error {
	for _, entry := range entries {
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_log(project_id,job_id,job_revision,kind,actor_id,worker_id,body,detail,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			j.ProjectID, j.ID, j.Revision, entry.kind, scope.PrincipalID, scope.WorkerID, entry.body, entry.detail, j.UpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

// readJobFinish is the job read's view, with the "Done when" versions.
func readJobFinish(ctx context.Context, tx *sql.Tx, project, id string) (*jobFinish, error) {
	f, err := readFinish(ctx, tx, project, id)
	if err != nil {
		return nil, err
	}
	f.Versions = []doneWhenVersion{}
	rows, err := tx.QueryContext(ctx, `SELECT body,worker_id,created_at FROM job_log WHERE project_id=?1 AND job_id=?2 AND kind=?3
		AND (sequence IN (SELECT sequence FROM job_log WHERE project_id=?1 AND job_id=?2 AND kind=?3 ORDER BY sequence DESC LIMIT ?4)
		OR sequence=(SELECT min(sequence) FROM job_log WHERE project_id=?1 AND job_id=?2 AND kind=?3)) ORDER BY sequence DESC`, project, id, logDoneWhen, doneWhenVersionsShown)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var version doneWhenVersion
		if err := rows.Scan(&version.Text, &version.WorkerID, &version.CreatedAt); err != nil {
			return nil, err
		}
		f.Versions = append(f.Versions, version)
	}
	return &f, rows.Err()
}

// requireOtherWorker refuses the worker that built the result, and the one that
// had the job when it was recorded. FireController knows workers, not chats, so
// two chats that act as one worker can't check each other.
func (f jobFinish) requireOtherWorker(scope core.Scope, holder, action string) error {
	if err := requireAgent(scope); err != nil {
		return err
	}
	if scope.WorkerID == holder || f.Result != nil && scope.WorkerID == f.Result.WorkerID {
		return core.Fail("check_needs_other_worker", "Another worker has to "+action+". Ask one with inbox_send (kind question) and name this job.", http.StatusConflict)
	}
	return nil
}

// applyFinishEdit works out the job's new finish from one edit, and sets
// next.Status when a check finishes the job. It is the only place that decides
// whether a job that needs a check may complete.
func applyFinishEdit(scope core.Scope, f jobFinish, current job, next *job, req editRequest, at string) (jobFinish, []logEntry, error) {
	var entries []logEntry
	if current.Status == "completed" && next.Status == "completed" && f.NeedsCheck && (req.DoneWhen != nil || req.NeedsCheck != nil || req.Result != nil || req.Check != nil) {
		return f, nil, core.Fail("job_checked", "This job finished with a check. Reopen it before changing what was checked.", http.StatusConflict)
	}
	if current.Status == "completed" && next.Status != "completed" {
		f.Result, f.Check, f.holderID = nil, nil, ""
	}
	if req.DoneWhen != nil && *req.DoneWhen != f.DoneWhen {
		f.DoneWhen = *req.DoneWhen
		entries = append(entries, logEntry{kind: logDoneWhen, body: f.DoneWhen})
	}
	if req.NeedsCheck != nil && *req.NeedsCheck != f.NeedsCheck {
		kind := logCheckNeeded
		if !*req.NeedsCheck {
			holder := current.WorkerID
			if f.Result != nil && f.holderID != "" {
				holder = f.holderID
			}
			if err := f.requireOtherWorker(scope, holder, "switch the check off"); err != nil {
				return f, nil, err
			}
			kind = logCheckDropped
		}
		f.NeedsCheck = *req.NeedsCheck
		entries = append(entries, logEntry{kind: kind})
	}
	if f.NeedsCheck && f.DoneWhen == "" {
		return f, nil, core.Fail("done_when_required", "A job that needs a check has to say when it is done. Write done_when.", http.StatusConflict)
	}
	if req.Result != nil && (f.Result == nil || f.Result.Delivered != req.Result.Delivered || f.Result.HowChecked != req.Result.HowChecked) {
		f.Result = &jobResult{Delivered: req.Result.Delivered, HowChecked: req.Result.HowChecked, WorkerID: scope.WorkerID, CreatedAt: at}
		f.Check, f.holderID = nil, next.WorkerID
		entries = append(entries, logEntry{kind: logResult, body: f.Result.Delivered, detail: f.Result.HowChecked})
	}
	if req.Check != nil {
		switch {
		case !f.NeedsCheck:
			return f, nil, core.Fail("check_not_needed", "This job doesn't ask for a check. Set needs_check first.", http.StatusConflict)
		case f.Result == nil:
			return f, nil, core.Fail("result_required", "There is no result to check yet.", http.StatusConflict)
		}
		if err := f.requireOtherWorker(scope, f.holderID, "check the result"); err != nil {
			return f, nil, err
		}
		f.Check = &jobCheck{Matches: req.Check.passes(), Note: req.Check.Note, WorkerID: scope.WorkerID, CreatedAt: at}
		kind := logCheckDiffers
		if f.Check.Matches {
			kind, next.Status = logCheckMatches, "completed"
		}
		entries = append(entries, logEntry{kind: kind, body: f.Check.Note})
	}
	if current.Status != "completed" && next.Status == "completed" && f.NeedsCheck && !req.Check.passes() {
		if f.Result == nil {
			return f, nil, core.Fail("result_required", "This job needs a check before it can finish. Record the result first, then ask another worker to check it against done_when.", http.StatusConflict)
		}
		return f, nil, core.Fail("check_required", "This job needs a check before it can finish. Ask another worker to compare the result with done_when and record it with job_update check.", http.StatusConflict)
	}
	if req.ApprovedWork != nil && *req.ApprovedWork != "" && next.Status == "completed" {
		return f, nil, core.Fail("approved_work_left", "A finished job has no approved work left. Keep it open, or leave approved_work empty.", http.StatusConflict)
	}
	approved := f.approvedWork
	if req.ApprovedWork != nil {
		approved = *req.ApprovedWork
	}
	if next.Status == "completed" {
		approved = ""
	}
	if approved != f.approvedWork {
		f.approvedWork = approved
		entries = append(entries, logEntry{kind: logApproved, body: approved})
	}
	return f, entries, nil
}

// tellCheckDiffers gives the assignee a check that did not match.
func tellCheckDiffers(ctx context.Context, tx *sql.Tx, scope core.Scope, j job, f jobFinish) error {
	if j.WorkerID == "" {
		return nil
	}
	_, err := inbox.PublishControllerMessage(ctx, tx, scope, fmt.Sprintf("job-check:%s:%d", j.ID, j.Revision), j.WorkerID,
		fmt.Sprintf("Job %s (%s) was checked and doesn't match its \"Done when\" yet.\n\n%s\n\nFix what differs, then record the result again for another check.", j.ID, j.Title, f.Check.Note))
	return err
}

// startFinish records what a new job already says about its end.
func startFinish(ctx context.Context, tx *sql.Tx, scope core.Scope, j job, req createRequest) error {
	if req.DoneWhen == "" && !req.NeedsCheck && req.ApprovedWork == "" {
		return nil
	}
	if req.NeedsCheck && j.Status == "completed" {
		return core.Fail("check_required", "A job that needs a check can't be created as completed.", http.StatusConflict)
	}
	edit := editRequest{DoneWhen: &req.DoneWhen, NeedsCheck: &req.NeedsCheck, ApprovedWork: &req.ApprovedWork}
	f, entries, err := applyFinishEdit(scope, jobFinish{}, j, &j, edit, j.CreatedAt)
	if err != nil {
		return err
	}
	if err := storeFinish(ctx, tx, j.ProjectID, j.ID, f); err != nil {
		return err
	}
	return appendLog(ctx, tx, scope, j, entries)
}
