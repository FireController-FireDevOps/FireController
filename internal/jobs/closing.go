package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/joblog"
)

// A job closes in one of two ways: done, with what was delivered and a pick for
// the What changed page, or dropped, with a reason. Jobs closed before this say
// neither. See docs/job-finish.md.
const (
	closedDone    = "done"
	closedDropped = "dropped"

	changeBig   = "big"
	changeSmall = "small"
	changeNone  = "none"

	dropReplaced = "replaced"
	dropOther    = "other"
)

// dropReasons are the presets. Only "other" has to be explained.
var dropReasons = []string{"redundant", dropReplaced, "not_worth_it", "not_needed", dropOther}

const maxDropNoteBytes = 1000

// jobClosingHeader asks for how jobs closed and how big their changes are.
// Older clients refuse fields they don't know.
const jobClosingHeader = "X-FC-Job-Closing"

// closedAtSQL is when the closed job j was last closed: the first edit after it
// was last open. Every edit's event holds the status it left, so this also
// works for jobs closed before job_log, and a later edit doesn't move the job.
// An imported job has no such event until it is edited.
const closedAtSQL = `coalesce((SELECT e.created_at FROM events e WHERE e.project_id=j.project_id AND e.resource_id=j.id AND e.event_type IN ('job.created','job.updated')
	AND e.revision>coalesce((SELECT o.revision FROM events o WHERE o.project_id=j.project_id AND o.resource_id=j.id AND o.event_type IN ('job.created','job.updated')
		AND json_extract(o.payload_json,'$.status')<>'completed' ORDER BY o.revision DESC LIMIT 1),0) ORDER BY e.revision LIMIT 1),j.updated_at)`

func wantsJobClosing(r *http.Request) bool { return r.Header.Get(jobClosingHeader) == "1" }

// dropInput closes a job that won't be done.
type dropInput struct {
	Reason     string `json:"reason"`
	Note       string `json:"note,omitempty"`
	ReplacedBy string `json:"replaced_by,omitempty"`
}

type jobDrop struct {
	Reason     string `json:"reason"`
	Note       string `json:"note"`
	ReplacedBy string `json:"replaced_by"`
	WorkerID   string `json:"worker_id"`
	CreatedAt  string `json:"created_at"`
}

func validateClosing(req editRequest) error {
	if drop := req.Dropped; drop != nil {
		bad := func(message string) error { return core.Fail("validation_failed", message, http.StatusBadRequest) }
		switch {
		case !slices.Contains(dropReasons, drop.Reason):
			return bad("dropped needs a reason: redundant, replaced, not_worth_it, not_needed or other.")
		case drop.Reason == dropReplaced && !validPrimaryID(drop.ReplacedBy):
			return bad("Name the job that replaces this one in dropped.replaced_by.")
		case drop.Reason != dropReplaced && drop.ReplacedBy != "":
			return bad("dropped.replaced_by goes with the reason replaced.")
		case !validCheckpointText(drop.Note, maxDropNoteBytes, drop.Reason == dropOther):
			return bad("dropped.note says why, in at most 1000 bytes. The reason other needs one.")
		case req.Status != nil && *req.Status != "completed":
			return bad("dropped closes the job. Leave status out.")
		case req.Result != nil || req.Check != nil:
			return bad("A job is either done, with a result, or dropped. Send one of them.")
		case req.WhatChanged != nil && req.WhatChanged.Size != changeNone:
			return bad("A dropped job isn't listed on What changed. Leave what_changed out.")
		}
	}
	return validateWhatChanged(req.WhatChanged)
}

func validateWhatChanged(note *whatChanged) error {
	if note == nil {
		return nil
	}
	title, body := note.words()
	ok := false
	switch note.Size {
	case "":
		ok = note.Title != nil && note.Body != nil && validSummary(title, body)
	case changeNone:
		ok = title == "" && body == ""
	case changeBig, changeSmall:
		// The body can be left out: a small change is one line, and an entry
		// that is only changing size keeps the text it has.
		if body == "" {
			body = title
		}
		ok = title != "" && validSummary(title, body)
	}
	if !ok {
		return core.Fail("validation_failed", "what_changed needs a title up to 240 bytes, a body up to 2000 bytes and a size: big, or small for a one-liner that needs no body. Use size none alone when there is nothing to see. An empty title and body withdraw the job's entries.", http.StatusBadRequest)
	}
	return nil
}

func (w *whatChanged) words() (title, body string) {
	if w.Title != nil {
		title = *w.Title
	}
	if w.Body != nil {
		body = *w.Body
	}
	return title, body
}

// changePlan is what an edit does to the job's What changed entries.
type changePlan struct {
	// write stores the words as the current summary; resize only moves an entry.
	write, resize     bool
	title, body, size string
	// listed is whether the job has entries after the edit.
	listed bool
}

// planChange works out what_changed against the entries the job already has.
func planChange(ctx context.Context, tx *sql.Tx, project, job string, req *whatChanged, current Summary) (changePlan, error) {
	plan := changePlan{listed: current.Title != ""}
	if req == nil {
		return plan, nil
	}
	plan.title, plan.body = req.words()
	if plan.title == "" {
		plan.write, plan.listed = plan.listed, false
		return plan, nil
	}
	var body, size string
	err := tx.QueryRowContext(ctx, `SELECT body,size FROM job_change_entries WHERE project_id=? AND job_id=? AND title=?`, project, job, plan.title).Scan(&body, &size)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return plan, err
	}
	plan.size, plan.listed = req.Size, true
	if plan.size == "" {
		plan.size = size
	}
	if plan.size == "" {
		return plan, core.Fail("change_size_required", "Say how big this change is, in what_changed.size: big if people will use or notice it, small for a one-liner under Smaller changes, or none, without a title, if there is nothing to see.", http.StatusConflict)
	}
	sizeOnly := plan.body == "" && body != ""
	switch {
	case sizeOnly:
		plan.body = body
	case plan.body == "":
		plan.body = plan.title
	}
	if plan.size == changeBig && plan.body == plan.title {
		return plan, core.Fail("change_body_required", "A big change is shown in full. Say what is different in what_changed.body.", http.StatusConflict)
	}
	plan.write = !sizeOnly && (current.Title != plan.title || current.Body != plan.body)
	plan.resize = !plan.write && size != plan.size
	return plan, nil
}

func resizeChange(ctx context.Context, tx *sql.Tx, project, job string, plan changePlan) error {
	_, err := tx.ExecContext(ctx, `UPDATE job_change_entries SET size=? WHERE project_id=? AND job_id=? AND title=?`, plan.size, project, job, plan.title)
	return err
}

// applyDrop closes the job as dropped. Dropping isn't finishing, so it needs no
// result and no check.
func applyDrop(ctx context.Context, tx *sql.Tx, scope core.Scope, f *jobFinish, current job, next *job, drop *dropInput, listed bool, at string) (joblog.Entry, error) {
	entry := joblog.Entry{Kind: joblog.Dropped, Body: drop.Note, Detail: drop.Reason}
	if current.Status == "completed" {
		return entry, core.Fail("job_closed", "This job is already closed. Reopen it before dropping it.", http.StatusConflict)
	}
	if listed {
		return entry, core.Fail("change_listed", "This job has entries on What changed, so part of it went live. Close it as done with a result, or withdraw them by sending what_changed with size none.", http.StatusConflict)
	}
	if drop.ReplacedBy != "" {
		if drop.ReplacedBy == current.ID {
			return entry, core.Fail("validation_failed", "A job can't replace itself. Name the other job in dropped.replaced_by.", http.StatusBadRequest)
		}
		if _, err := readJob(ctx, tx, current.ProjectID, drop.ReplacedBy); err != nil {
			var failed *core.Error
			if errors.As(err, &failed) && failed.Status == http.StatusNotFound {
				return entry, core.Fail("replacement_not_found", "dropped.replaced_by isn't a job in this project.", http.StatusConflict)
			}
			return entry, err
		}
		entry.Body = "Replaced by job " + drop.ReplacedBy + "."
		if drop.Note != "" {
			entry.Body += "\n\n" + drop.Note
		}
	}
	next.Status, f.ClosedAs = "completed", closedDropped
	f.Dropped = &jobDrop{Reason: drop.Reason, Note: drop.Note, ReplacedBy: drop.ReplacedBy, WorkerID: scope.WorkerID, CreatedAt: at}
	return entry, nil
}

// closingIncomplete says everything that is missing, so one more call is enough.
func closingIncomplete(result, picked bool) error {
	missing := ""
	if !result {
		missing = " result, with delivered: what there is now that there wasn't."
	}
	if !picked {
		if missing != "" {
			missing += " And"
		}
		missing += " what_changed, with size big (people will use or notice it; add title and body), small (a one-liner; add title) or none (nothing to see)."
	}
	return core.Fail("closing_incomplete", "To finish this job, send"+missing+" If it won't be done, close it with dropped and a reason instead: redundant, replaced, not_worth_it, not_needed or other.", http.StatusConflict)
}

type jobClosing struct{ closedAs, reason string }

// readClosings says how the listed jobs closed. Open and older jobs are left out.
func readClosings(ctx context.Context, tx *sql.Tx, project string, ids []string) (map[string]jobClosing, error) {
	wanted, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT job_id,closed_as,drop_reason FROM job_finish WHERE project_id=? AND job_id IN (SELECT value FROM json_each(?)) AND closed_as<>''`, project, string(wanted))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]jobClosing{}
	for rows.Next() {
		var id string
		var closing jobClosing
		if err := rows.Scan(&id, &closing.closedAs, &closing.reason); err != nil {
			return nil, err
		}
		out[id] = closing
	}
	return out, rows.Err()
}

// readChangePick is the job's pick for What changed: the size of its biggest
// entry, none, or empty when nobody has said.
func readChangePick(ctx context.Context, tx *sql.Tx, project, id string, f jobFinish) (string, error) {
	var size sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT min(size) FROM job_change_entries WHERE project_id=? AND job_id=?`, project, id).Scan(&size); err != nil {
		return "", err
	}
	if !size.Valid && f.noChange {
		return changeNone, nil
	}
	return size.String, nil
}
