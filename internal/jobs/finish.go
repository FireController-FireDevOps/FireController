package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/joblog"
)

// How a job finishes: what done means, what was delivered, how that was
// checked, and an optional check by a chat that didn't build it. FireController
// knows workers, not chats, so it can't refuse the builder: it says when the
// check came from the same worker. See docs/job-finish.md.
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
)

// jobFinishHeader asks for finish on a job read. Older clients refuse fields
// they don't know, so it is only sent when asked for.
const jobFinishHeader = "X-FC-Job-Finish"

func wantsJobFinish(r *http.Request) bool { return r.Header.Get(jobFinishHeader) == "1" }

// jobSummaryRevisionHeader asks for summary_revision on a job read, which
// older strict clients would refuse.
const jobSummaryRevisionHeader = "X-FC-Job-Summary-Revision"

func wantsJobSummaryRevision(r *http.Request) bool {
	return r.Header.Get(jobSummaryRevisionHeader) == "1"
}

type jobResult struct {
	Delivered  string `json:"delivered"`
	HowChecked string `json:"how_checked"`
	WorkerID   string `json:"worker_id"`
	CreatedAt  string `json:"created_at"`
}

type jobCheck struct {
	Matches  bool   `json:"matches"`
	Note     string `json:"note"`
	WorkerID string `json:"worker_id"`
	// SameWorker is true when the worker that built the result, or had the job
	// then, is also the one that checked it.
	SameWorker bool   `json:"same_worker"`
	CreatedAt  string `json:"created_at"`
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
	// CheckOffReason says why the check was switched off, if it was.
	CheckOffReason string `json:"check_off_reason"`
	// Versions are the original "Done when" and the newest ones, newest first.
	Versions []doneWhenVersion `json:"done_when_versions"`
	// ClosedAs is done or dropped. It is empty on an open job and on one closed
	// before jobs said how.
	ClosedAs string   `json:"closed_as,omitempty"`
	Dropped  *jobDrop `json:"dropped,omitempty"`
	// WhatChanged is the pick for the What changed page: big, small or none.
	WhatChanged string `json:"what_changed,omitempty"`
	noChange    bool
	holderID    string
	// approvedWork is what the user has said yes to and isn't finished.
	approvedWork string
	approvedBy   string
}

// resultInput records the result on a job edit.
type resultInput struct {
	Delivered  string `json:"delivered"`
	HowChecked string `json:"how_checked,omitempty"`
}

// checkInput records a check of the result on a job edit.
type checkInput struct {
	Matches *bool  `json:"matches"`
	Note    string `json:"note"`
}

func (c *checkInput) passes() bool { return c != nil && c.Matches != nil && *c.Matches }

func validateFinish(doneWhen, approvedWork, checkOffReason *string, needsCheck *bool, result *resultInput, check *checkInput) error {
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
		return core.Fail("validation_failed", "check needs matches (true or false) and a note of at most 2000 bytes: which chat checked, what you compared, and what differs.", http.StatusBadRequest)
	}
	if check != nil && result != nil {
		return core.Fail("validation_failed", "Record the result first. The check is a separate edit, by a chat that didn't build it.", http.StatusBadRequest)
	}
	if checkOffReason != nil && (needsCheck == nil || *needsCheck || !validCheckpointText(*checkOffReason, maxCheckNoteBytes, true)) {
		return core.Fail("validation_failed", "check_off_reason goes with needs_check false and says why, in at most 2000 bytes.", http.StatusBadRequest)
	}
	return nil
}

func readFinish(ctx context.Context, q queryer, project, id string) (jobFinish, error) {
	var f jobFinish
	var result jobResult
	var check jobCheck
	var drop jobDrop
	var state string
	err := q.QueryRowContext(ctx, `SELECT done_when,needs_check,delivered,how_checked,builder_id,holder_id,result_at,check_state,check_note,checker_id,check_at,approved_work,approved_by,
		closed_as,drop_reason,drop_note,replaced_by,dropped_by,dropped_at,no_change
		FROM job_finish WHERE project_id=? AND job_id=?`, project, id).Scan(&f.DoneWhen, &f.NeedsCheck, &result.Delivered, &result.HowChecked, &result.WorkerID,
		&f.holderID, &result.CreatedAt, &state, &check.Note, &check.WorkerID, &check.CreatedAt, &f.approvedWork, &f.approvedBy,
		&f.ClosedAs, &drop.Reason, &drop.Note, &drop.ReplacedBy, &drop.WorkerID, &drop.CreatedAt, &f.noChange)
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
		check.SameWorker = f.builtBy(check.WorkerID)
		f.Check = &check
	}
	if f.ClosedAs == closedDropped {
		f.Dropped = &drop
	}
	return f, nil
}

func storeFinish(ctx context.Context, tx *sql.Tx, project, id string, f jobFinish) error {
	var result jobResult
	var check jobCheck
	var drop jobDrop
	state := ""
	if f.Dropped != nil {
		drop = *f.Dropped
	}
	if f.Result != nil {
		result = *f.Result
	}
	if f.Check != nil {
		check, state = *f.Check, checkDiffers
		if check.Matches {
			state = checkMatches
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO job_finish(project_id,job_id,done_when,needs_check,delivered,how_checked,builder_id,holder_id,result_at,check_state,check_note,checker_id,check_at,approved_work,approved_by,
		closed_as,drop_reason,drop_note,replaced_by,dropped_by,dropped_at,no_change)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, project, id, f.DoneWhen, f.NeedsCheck, result.Delivered, result.HowChecked, result.WorkerID, f.holderID, result.CreatedAt,
		state, check.Note, check.WorkerID, check.CreatedAt, f.approvedWork, f.approvedBy,
		f.ClosedAs, drop.Reason, drop.Note, drop.ReplacedBy, drop.WorkerID, drop.CreatedAt, f.noChange)
	return err
}

// readJobFinish is the job read's view, with the "Done when" versions.
func readJobFinish(ctx context.Context, tx *sql.Tx, project, id string, closing bool) (*jobFinish, error) {
	f, err := readFinish(ctx, tx, project, id)
	if err != nil {
		return nil, err
	}
	if !closing {
		f.ClosedAs, f.Dropped = "", nil
	} else if f.WhatChanged, err = readChangePick(ctx, tx, project, id, f); err != nil {
		return nil, err
	}
	f.Versions = []doneWhenVersion{}
	if !f.NeedsCheck {
		err := tx.QueryRowContext(ctx, `SELECT body FROM job_log WHERE project_id=? AND job_id=? AND kind=? ORDER BY sequence DESC LIMIT 1`, project, id, joblog.CheckDropped).Scan(&f.CheckOffReason)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT body,worker_id,created_at FROM job_log WHERE project_id=?1 AND job_id=?2 AND kind=?3
		AND (sequence IN (SELECT sequence FROM job_log WHERE project_id=?1 AND job_id=?2 AND kind=?3 ORDER BY sequence DESC LIMIT ?4)
		OR sequence=(SELECT min(sequence) FROM job_log WHERE project_id=?1 AND job_id=?2 AND kind=?3)) ORDER BY sequence DESC`, project, id, joblog.DoneWhen, doneWhenVersionsShown)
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

// builtBy is true for the worker that recorded the result and the one that had
// the job then.
func (f jobFinish) builtBy(worker string) bool {
	return f.Result != nil && (worker == f.Result.WorkerID || worker == f.holderID)
}

// applyFinishEdit works out the job's new finish from one edit, and sets
// next.Status when a check or a drop closes the job. It is the only place that
// decides whether a job may close. Listed is whether the job has entries on the
// What changed page after this edit.
func applyFinishEdit(ctx context.Context, tx *sql.Tx, scope core.Scope, f jobFinish, current job, next *job, req editRequest, listed bool, at string) (jobFinish, []joblog.Entry, error) {
	var entries []joblog.Entry
	if current.Status == "completed" && next.Status == "completed" && f.NeedsCheck && (req.DoneWhen != nil || req.NeedsCheck != nil || req.Result != nil || req.Check != nil) {
		return f, nil, core.Fail("job_checked", "This job finished with a check. Reopen it before changing what was checked.", http.StatusConflict)
	}
	if current.Status == "completed" && next.Status != "completed" {
		f.Result, f.Check, f.holderID = nil, nil, ""
		f.ClosedAs, f.Dropped, f.noChange = "", nil, false
	}
	if req.WhatChanged != nil {
		f.noChange = req.WhatChanged.Size == changeNone
	}
	if req.Dropped != nil {
		entry, err := applyDrop(ctx, tx, scope, &f, current, next, req.Dropped, listed, at)
		if err != nil {
			return f, nil, err
		}
		entries = append(entries, entry)
	}
	finishing := current.Status != "completed" && f.ClosedAs == ""
	if req.DoneWhen != nil && *req.DoneWhen != f.DoneWhen {
		f.DoneWhen = *req.DoneWhen
		entries = append(entries, joblog.Entry{Kind: joblog.DoneWhen, Body: f.DoneWhen})
	}
	if req.NeedsCheck != nil && *req.NeedsCheck != f.NeedsCheck {
		entry := joblog.Entry{Kind: joblog.CheckNeeded}
		if !*req.NeedsCheck {
			if err := requireAgent(scope); err != nil {
				return f, nil, err
			}
			if req.CheckOffReason == nil {
				return f, nil, core.Fail("check_off_reason_required", "Say why this job no longer needs a check, in check_off_reason. It stays in the job's history.", http.StatusConflict)
			}
			entry = joblog.Entry{Kind: joblog.CheckDropped, Body: *req.CheckOffReason}
		}
		f.NeedsCheck = *req.NeedsCheck
		entries = append(entries, entry)
	}
	if f.NeedsCheck && f.DoneWhen == "" {
		return f, nil, core.Fail("done_when_required", "A job that needs a check has to say when it is done. Write done_when.", http.StatusConflict)
	}
	if req.Result != nil && (f.Result == nil || f.Result.Delivered != req.Result.Delivered || f.Result.HowChecked != req.Result.HowChecked) {
		f.Result = &jobResult{Delivered: req.Result.Delivered, HowChecked: req.Result.HowChecked, WorkerID: scope.WorkerID, CreatedAt: at}
		f.Check, f.holderID = nil, next.WorkerID
		entries = append(entries, joblog.Entry{Kind: joblog.Result, Body: f.Result.Delivered, Detail: f.Result.HowChecked})
	}
	if req.Check != nil {
		switch {
		case !f.NeedsCheck:
			return f, nil, core.Fail("check_not_needed", "This job doesn't ask for a check. Set needs_check first.", http.StatusConflict)
		case f.Result == nil:
			return f, nil, core.Fail("result_required", "There is no result to check yet.", http.StatusConflict)
		}
		if err := requireAgent(scope); err != nil {
			return f, nil, err
		}
		f.Check = &jobCheck{Matches: req.Check.passes(), Note: req.Check.Note, WorkerID: scope.WorkerID, SameWorker: f.builtBy(scope.WorkerID), CreatedAt: at}
		kind := joblog.CheckDiffers
		if f.Check.Matches {
			kind, next.Status = joblog.CheckMatches, "completed"
		}
		entry := joblog.Entry{Kind: kind, Body: f.Check.Note}
		if f.Check.SameWorker {
			entry.Detail = joblog.SameWorker
		}
		entries = append(entries, entry)
	}
	if finishing && next.Status == "completed" && f.NeedsCheck && !req.Check.passes() {
		if f.Result == nil {
			return f, nil, core.Fail("result_required", "This job needs a check before it can finish. Record the result first, then ask a chat that didn't build it to check it against done_when.", http.StatusConflict)
		}
		return f, nil, core.Fail("check_required", "This job needs a check before it can finish. Ask a chat that didn't build it to compare the result with done_when and record it with job_update check. If a check no longer makes sense, switch it off with a reason.", http.StatusConflict)
	}
	// A result to be checked asks for the pick too: the builder knows it best.
	if picked := listed || f.noChange; finishing && (next.Status == "completed" && (f.Result == nil || !picked) || f.NeedsCheck && req.Result != nil && !picked) {
		return f, nil, closingIncomplete(f.Result != nil, picked)
	}
	if finishing && next.Status == "completed" {
		f.ClosedAs = closedDone
	}
	approved := f.approvedWork
	if req.ApprovedWork != nil {
		approved = *req.ApprovedWork
	}
	if next.Status == "completed" && approved != "" {
		return f, nil, core.Fail("approved_work_left", "The user approved work that is still on this job. Finish it first. If it is done, or the user no longer wants it, empty approved_work in the same edit.", http.StatusConflict)
	}
	if approved != f.approvedWork {
		f.approvedWork, f.approvedBy = approved, scope.WorkerID
		if approved == "" {
			f.approvedBy = ""
		}
		entries = append(entries, joblog.Entry{Kind: joblog.Approved, Body: approved})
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
	if j.Status == "completed" {
		return core.Fail("closing_incomplete", "Create the job first, then close it as done or dropped.", http.StatusConflict)
	}
	if req.DoneWhen == "" && !req.NeedsCheck && req.ApprovedWork == "" {
		return nil
	}
	edit := editRequest{DoneWhen: &req.DoneWhen, NeedsCheck: &req.NeedsCheck, ApprovedWork: &req.ApprovedWork}
	f, entries, err := applyFinishEdit(ctx, tx, scope, jobFinish{}, j, &j, edit, false, j.CreatedAt)
	if err != nil {
		return err
	}
	if err := storeFinish(ctx, tx, j.ProjectID, j.ID, f); err != nil {
		return err
	}
	return appendLog(ctx, tx, scope, j, entries)
}
