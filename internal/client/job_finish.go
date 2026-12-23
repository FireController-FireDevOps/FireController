package client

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
	worker := func(id string) bool { return id == "" || validID(id) }
	if !validDoneWhen(f.DoneWhen) || !checkpointText(f.CheckOffReason, 2000, false) || f.Versions == nil ||
		f.Result != nil && (!(JobResultInput{f.Result.Delivered, f.Result.HowChecked}).valid() || !worker(f.Result.WorkerID) || !validJobProgressTime(f.Result.CreatedAt)) ||
		f.Check != nil && (f.Result == nil || !(JobCheckInput{Note: f.Check.Note}).valid() || !validID(f.Check.WorkerID) || !validJobProgressTime(f.Check.CreatedAt)) {
		return false
	}
	for _, version := range f.Versions {
		if !validDoneWhen(version.Text) || !worker(version.WorkerID) || !validJobProgressTime(version.CreatedAt) {
			return false
		}
	}
	return true
}
