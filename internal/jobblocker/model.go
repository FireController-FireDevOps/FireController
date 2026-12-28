// Package jobblocker defines the typed job wait contract shared by clients and the service.
package jobblocker

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	Job      = "job"
	PRMerged = "pr_merged"
	CI       = "ci"
	Person   = "person"
	Text     = "text"

	MaxEntries = 20
	// MaxReadableEntries accommodates the old independent prerequisite limit
	// plus retained non-job waits and the one historically migrated wait.
	// It is not a write or archive limit.
	MaxReadableEntries = 2*MaxEntries + 1
	MaxTextBytes       = 4096
	MaxQuietSeconds    = 30 * 24 * 60 * 60
)

type Input struct {
	Kind       string `json:"kind"`
	JobID      string `json:"job_id,omitempty"`
	PullNumber int64  `json:"pull_number,omitempty"`
	WorkerID   string `json:"worker_id,omitempty"`
	Text       string `json:"text,omitempty"`
}

type Entry struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	JobID      string `json:"job_id,omitempty"`
	PullNumber int64  `json:"pull_number,omitempty"`
	WorkerID   string `json:"worker_id,omitempty"`
	Text       string `json:"text,omitempty"`
}

func (e Entry) Target() Input {
	return Input{Kind: e.Kind, JobID: e.JobID, PullNumber: e.PullNumber, WorkerID: e.WorkerID, Text: e.Text}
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

func (in Input) Valid() bool {
	if !validText(in.Text) {
		return false
	}
	switch in.Kind {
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
	return validID(e.ID) && e.Target().Valid()
}

// ValidCommandID accepts plain IDs only. A machine passes one as an argument to
// its own lookup command, so it can never be an option or a path.
func ValidCommandID(id string) bool {
	return len(id) <= 128 && commandID.MatchString(id)
}

var commandID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
