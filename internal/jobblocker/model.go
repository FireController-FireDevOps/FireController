// Package jobblocker defines the typed job wait contract shared by clients and the service.
package jobblocker

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	Job      = "job"
	Changed  = "job_changed"
	Date     = "date"
	Codex    = "codex_usage"
	Idea     = "idea"
	PRMerged = "pr_merged"
	CI       = "ci"
	Person   = "person"
	Text     = "text"
	// Command waits for a long command on the machine of the job's worker.
	Command = "command"

	MaxEntries = 20
	// MaxReadableEntries accommodates the old independent prerequisite limit
	// plus retained non-job waits and the one historically migrated wait.
	// It is not a write or archive limit.
	MaxReadableEntries = 2*MaxEntries + 1
	MaxTextBytes       = 4096
	MaxQuietSeconds    = 30 * 24 * 60 * 60
	// A command wait always ends: its worker is woken at the time limit even
	// when nobody reports how the command ended.
	MinWaitSeconds = 60
	MaxWaitSeconds = 24 * 60 * 60
)

type Input struct {
	Kind          string `json:"kind"`
	JobID         string `json:"job_id,omitempty"`
	SinceRevision int64  `json:"since_revision,omitempty"`
	PullNumber    int64  `json:"pull_number,omitempty"`
	WorkerID      string `json:"worker_id,omitempty"`
	Text          string `json:"text,omitempty"`
	// CommandID is the ID the machine's own command runner gave the command.
	CommandID   string `json:"command_id,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
	Until       string `json:"until,omitempty"`
}

type Entry struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	JobID         string `json:"job_id,omitempty"`
	SinceRevision int64  `json:"since_revision,omitempty"`
	PullNumber    int64  `json:"pull_number,omitempty"`
	WorkerID      string `json:"worker_id,omitempty"`
	Text          string `json:"text,omitempty"`
	CommandID     string `json:"command_id,omitempty"`
	// Host is where the command runs and Until when the wait ends regardless.
	Host  string `json:"host,omitempty"`
	Until string `json:"until,omitempty"`
	// QuestionID is the job question that owns this wait. It is not on the
	// wire: job reads show the question itself, with its blocker_id.
	QuestionID string `json:"-"`
}

func (e Entry) Target() Input {
	in := Input{Kind: e.Kind, JobID: e.JobID, SinceRevision: e.SinceRevision, PullNumber: e.PullNumber, WorkerID: e.WorkerID, Text: e.Text, CommandID: e.CommandID}
	if e.Kind == Date {
		in.Until = e.Until
	}
	return in
}

type Clear struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
}

type Resolution struct {
	Blocker  Entry  `json:"blocker"`
	Outcome  string `json:"outcome"`
	Evidence string `json:"evidence,omitempty"`
}

func validID(id string) bool {
	return id != "" && len(id) <= 128 && utf8.ValidString(id) &&
		strings.TrimSpace(id) == id && !strings.ContainsFunc(id, unicode.IsControl)
}

func validText(value string) bool {
	return len(value) <= MaxTextBytes && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 && r != '\n' && r != '\r' && r != '\t' || r == 0x7f })
}

// ValidCommandID accepts plain IDs only. A machine passes one as an argument to
// its own lookup command, so it can never be an option or a path.
func ValidCommandID(id string) bool {
	return len(id) <= 128 && commandID.MatchString(id)
}

var commandID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (in Input) Valid() bool {
	if !validText(in.Text) || in.Kind != Changed && in.SinceRevision != 0 || in.Kind != Date && in.Until != "" {
		return false
	}
	if in.Kind == Command {
		return ValidCommandID(in.CommandID) && in.WaitSeconds >= MinWaitSeconds && in.WaitSeconds <= MaxWaitSeconds &&
			in.JobID == "" && in.WorkerID == "" && in.PullNumber == 0 && strings.TrimSpace(in.Text) != ""
	}
	if in.CommandID != "" || in.WaitSeconds != 0 {
		return false
	}
	switch in.Kind {
	case Date:
		t, err := time.Parse(time.RFC3339, in.Until)
		return err == nil && t.Unix() > 0 && t.UTC().Format(time.RFC3339) == in.Until && in == (Input{Kind: Date, Until: in.Until})
	case Codex:
		return validID(in.WorkerID) && in == (Input{Kind: Codex, WorkerID: in.WorkerID})
	case Idea:
		return in == (Input{Kind: Idea})
	case Changed:
		return validID(in.JobID) && in.SinceRevision > 0 && in == (Input{Kind: Changed, JobID: in.JobID, SinceRevision: in.SinceRevision})
	case Job:
		return validID(in.JobID) && in.WorkerID == "" && in.PullNumber == 0 && in.Text == ""
	case PRMerged, CI:
		return in.PullNumber > 0 && in.PullNumber <= 2147483647 && in.JobID == "" && in.WorkerID == "" && in.Text == ""
	case Person:
		return validID(in.WorkerID) && in.JobID == "" && in.PullNumber == 0 && strings.TrimSpace(in.Text) != ""
	case Text:
		return in.WorkerID == "" && in.JobID == "" && in.PullNumber == 0 && strings.TrimSpace(in.Text) != ""
	}
	return false
}

func (c Clear) Valid() bool {
	return validID(c.ID) && validText(c.Reason)
}

func (e Entry) Valid() bool {
	target := e.Target()
	if e.Kind == Command {
		target.WaitSeconds = MinWaitSeconds
		if _, err := time.Parse(time.RFC3339, e.Until); err != nil || e.Host == "" {
			return false
		}
	} else if e.Host != "" || e.Kind != Date && e.Until != "" {
		return false
	}
	return validID(e.ID) && target.Valid()
}
