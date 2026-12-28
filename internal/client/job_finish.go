package client

import "math"

// JobFinish says what done means for a job, what was delivered and whether a
// check confirmed that the two match. See docs/job-finish.md.
type JobFinish struct {
	DoneWhen   string     `json:"done_when"`
	NeedsCheck bool       `json:"needs_check"`
	Result     *JobResult `json:"result,omitempty"`
	Check      *JobCheck  `json:"check,omitempty"`
	// CheckOffReason says why the check was switched off, if it was.
	CheckOffReason string `json:"check_off_reason"`
	// Versions are the original "Done when" and the newest ones, newest first.
	Versions []JobDoneWhenVersion `json:"done_when_versions"`
	// ClosedAs is done or dropped; empty when open or closed before jobs said how.
	ClosedAs string   `json:"closed_as,omitempty"`
	Dropped  *JobDrop `json:"dropped,omitempty"`
	// WhatChanged is the pick for the What changed page: big, small or none.
	WhatChanged string `json:"what_changed,omitempty"`
}

type JobDrop struct {
	Reason     string `json:"reason"`
	Note       string `json:"note"`
	ReplacedBy string `json:"replaced_by"`
	WorkerID   string `json:"worker_id"`
	CreatedAt  string `json:"created_at"`
}

// JobDropInput says why a job won't be done: redundant, replaced (with
// ReplacedBy), not_worth_it, not_needed, or other (with Note).
type JobDropInput struct {
	Reason     string `json:"reason"`
	Note       string `json:"note,omitempty"`
	ReplacedBy string `json:"replaced_by,omitempty"`
}

func (d JobDropInput) valid() bool {
	switch d.Reason {
	case "redundant", "not_worth_it", "not_needed", "other":
		if d.ReplacedBy != "" {
			return false
		}
	case "replaced":
		if !validID(d.ReplacedBy) {
			return false
		}
	default:
		return false
	}
	return checkpointText(d.Note, 1000, d.Reason == "other")
}

func (w WhatChanged) valid() bool {
	if w.ExpectedRevision != nil && (*w.ExpectedRevision < 0 || *w.ExpectedRevision == math.MaxInt64) {
		return false
	}
	switch w.Size {
	case "":
		return validSummaryText(w.Title, w.Body)
	case "none":
		return w.Title == "" && w.Body == ""
	case "big", "small":
		// A small change needs no body, and neither does a change of size.
		body := w.Body
		if body == "" {
			body = w.Title
		}
		return w.Title != "" && validSummaryText(w.Title, body)
	}
	return false
}

// A drop closes the job by itself and has no result, check or entry.
func validClosing(p UpdateJobRequest) bool {
	if p.WhatChanged != nil && !p.WhatChanged.valid() {
		return false
	}
	return p.Dropped == nil || p.Dropped.valid() && p.Result == nil && p.Check == nil &&
		(p.Status == nil || *p.Status == "completed") && (p.WhatChanged == nil || p.WhatChanged.Size == "none")
}

func validClosedAs(closed, reason string) bool {
	return reason == "" && (closed == "" || closed == "done") || reason != "" && closed == "dropped"
}

type JobResult struct {
	Delivered  string `json:"delivered"`
	HowChecked string `json:"how_checked"`
	WorkerID   string `json:"worker_id"`
	CreatedAt  string `json:"created_at"`
}

type JobCheck struct {
	Matches    bool   `json:"matches"`
	Note       string `json:"note"`
	WorkerID   string `json:"worker_id"`
	SameWorker bool   `json:"same_worker"`
	CreatedAt  string `json:"created_at"`
}

type JobDoneWhenVersion struct {
	Text      string `json:"text"`
	WorkerID  string `json:"worker_id"`
	CreatedAt string `json:"created_at"`
}

type JobResultInput struct {
	Delivered  string `json:"delivered"`
	HowChecked string `json:"how_checked,omitempty"`
}

type JobCheckInput struct {
	Matches bool   `json:"matches"`
	Note    string `json:"note"`
}

func validDoneWhen(text string) bool { return checkpointText(text, 2000, false) }

func (r JobResultInput) valid() bool {
	return checkpointText(r.Delivered, 4<<10, true) && checkpointText(r.HowChecked, 2000, false)
}

func (c JobCheckInput) valid() bool { return checkpointText(c.Note, 2000, true) }

// An older service sends no finish.
func validJobFinish(f *JobFinish) bool {
	if f == nil {
		return true
	}
	reason := ""
	if f.Dropped != nil {
		reason = f.Dropped.Reason
		if reason == "" || !validJobProgressTime(f.Dropped.CreatedAt) {
			return false
		}
	}
	if !validClosedAs(f.ClosedAs, reason) {
		return false
	}
	// These authors are retained attribution, not request path selectors.
	// They were recorded from the same bounded worker scope as job summaries.
	// An agent check must still identify a nonempty worker; a result or "Done
	// when" edit may have been made without worker attribution.
	worker := validSummaryWorkerAttribution
	if !validDoneWhen(f.DoneWhen) || !checkpointText(f.CheckOffReason, 2000, false) || f.Versions == nil ||
		f.Result != nil && (!(JobResultInput{f.Result.Delivered, f.Result.HowChecked}).valid() || !worker(f.Result.WorkerID) || !validJobProgressTime(f.Result.CreatedAt)) ||
		f.Check != nil && (f.Result == nil || !(JobCheckInput{Note: f.Check.Note}).valid() || f.Check.WorkerID == "" || !worker(f.Check.WorkerID) || !validJobProgressTime(f.Check.CreatedAt)) {
		return false
	}
	for _, version := range f.Versions {
		if !validDoneWhen(version.Text) || !worker(version.WorkerID) || !validJobProgressTime(version.CreatedAt) {
			return false
		}
	}
	return true
}
