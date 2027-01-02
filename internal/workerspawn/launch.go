// Package workerspawn defines the bounded worker launch protocol shared by the
// server, its clients and the host helper.
package workerspawn

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
)

const (
	MaxRoleBrief           = 8 << 10
	MaxJobBrief            = 32 << 10
	MaxExtraInstructions   = 8 << 10
	MaxRequestBytes        = 320 << 10
	HostWaitSeconds        = 4
	ProjectCheckoutMissing = "project_checkouts_missing"

	// SettingsMismatch fails a launch whose runtime opened the chat with another
	// model or effort than requested. No task was sent to that chat.
	SettingsMismatch = "launch_settings_mismatch"
	// EffortNotApplicable is the explicit choice for a model without effort
	// levels. The host passes no effort to the runtime.
	EffortNotApplicable = "not_applicable"

	// The host runtime would otherwise fill either gap with whatever its user
	// last selected.
	ModelRequired  = "Name the model the new worker should run on. There is no default."
	EffortRequired = "Name the reasoning effort for the new worker, or not_applicable for a model without effort levels. There is no default."
)

type Request struct {
	Name              string `json:"name"`
	WorkerType        string `json:"worker_type"`
	RoleBrief         string `json:"role_brief"`
	JobID             string `json:"job_id,omitempty"`
	ExpectedRevision  int64  `json:"expected_revision,omitempty"`
	Title             string `json:"title,omitempty"`
	Brief             string `json:"brief,omitempty"`
	Host              string `json:"host"`
	Kind              string `json:"kind"`
	Model             string `json:"model"`
	Effort            string `json:"effort"`
	PermissionMode    string `json:"permission_mode,omitempty"`
	ExtraInstructions string `json:"extra_instructions,omitempty"`
	// ShowVisitors goes with a new job, as in jobs_create.
	ShowVisitors bool `json:"show_visitors,omitempty"`
}

func (r Request) Valid() bool {
	existing := Token(r.JobID, 128) && r.ExpectedRevision > 0 && r.ExpectedRevision < math.MaxInt64 && r.Title == "" && r.Brief == "" && !r.ShowVisitors
	newJob := r.JobID == "" && r.ExpectedRevision == 0 && text(r.Title, 240, false) && strings.TrimSpace(r.Title) == r.Title && strings.TrimSpace(r.Brief) != "" && len(r.Brief) <= MaxJobBrief && utf8.ValidString(r.Brief)
	return (existing || newJob) && workermodel.ValidType(r.WorkerType) && text(r.Name, 200, false) &&
		strings.TrimSpace(r.Name) == r.Name && !strings.HasPrefix(r.Name, "-") &&
		strings.TrimSpace(r.RoleBrief) != "" && text(r.RoleBrief, MaxRoleBrief, true) && text(r.ExtraInstructions, MaxExtraInstructions, true) &&
		r.Launch("").ValidSettings()
}

// MissingSettings names the first launch setting a request left out, with the
// message that asks for it.
func (r Request) MissingSettings() (field, message string) {
	if field, missing := MissingRuntimeSettings(r.Model, r.Effort); missing != "" {
		return field, missing
	}
	if !workermodel.ValidType(r.WorkerType) {
		return "worker_type", workermodel.TypeRequired
	}
	return "", ""
}

// MissingRuntimeSettings also applies to a host opening a chat for an existing worker.
func MissingRuntimeSettings(model, effort string) (field, message string) {
	switch {
	case model == "":
		return "model", ModelRequired
	case effort == "":
		return "effort", EffortRequired
	}
	return "", ""
}

// Receipt reports the started settings only when the runtime reported them.
type Receipt struct {
	LaunchID      string `json:"launch_id"`
	WorkerID      string `json:"worker_id"`
	JobID         string `json:"job_id"`
	Host          string `json:"host"`
	Kind          string `json:"kind"`
	State         string `json:"state"`
	ChatID        string `json:"chat_id,omitempty"`
	Reason        string `json:"reason,omitempty"`
	StartedModel  string `json:"started_model,omitempty"`
	StartedEffort string `json:"started_effort,omitempty"`
}

type Launch struct {
	Host           string `json:"host"`
	Kind           string `json:"kind"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	PermissionMode string `json:"permission_mode,omitempty"`
	Name           string `json:"name"`
	Message        string `json:"message"`
}

func (r Request) Launch(message string) Launch {
	return Launch{Host: r.Host, Kind: r.Kind, Model: r.Model, Effort: r.Effort,
		PermissionMode: r.PermissionMode, Name: r.Name, Message: message}
}

func (l Launch) ValidSettings() bool {
	if !Token(l.Host, 253) || !option(l.Model, 128) || !option(l.Effort, 32) {
		return false
	}
	switch l.Kind {
	case "codex":
		return l.PermissionMode == ""
	case "claude":
		switch l.PermissionMode {
		case "default", "acceptEdits", "plan", "dontAsk", "auto":
			return true
		}
	}
	return false
}

func (l Launch) Valid() bool {
	return l.ValidSettings() && text(l.Name, 200, false) && strings.TrimSpace(l.Name) == l.Name &&
		!strings.HasPrefix(l.Name, "-") && text(l.Message, MaxExtraInstructions+4096, true) && strings.TrimSpace(l.Message) != ""
}

// Claim returns launch content only to the helper that acquired the claim.
type Claim struct {
	Launch     *Launch     `json:"launch,omitempty"`
	Assignment *Assignment `json:"assignment,omitempty"`
}

// Assignment is the server-read exact job binding returned at claim time.
type Assignment struct {
	WorkerID string `json:"worker_id"`
	JobID    string `json:"job_id"`
	Revision int64  `json:"revision"`
}

func (a Assignment) Valid() bool {
	return Token(a.WorkerID, 128) && Token(a.JobID, 128) && a.Revision > 0
}

// ExistingLaunch is an explicit manual claim for a currently assigned job.
// There is no pending queue row for the automatic launcher to select.
type ExistingLaunch struct {
	Host       string     `json:"host"`
	Assignment Assignment `json:"assignment"`
}

func (l ExistingLaunch) Valid() bool { return Token(l.Host, 253) && l.Assignment.Valid() }

// WakeClaimGenerationHeader opts a known client into the additive exact wake
// registration receipt field. Old strict clients retain the original shape.
const WakeClaimGenerationHeader = "X-FC-Wake-Claim-Generation"

// WakeRegistration binds a new runtime chat to an exact claimed launch.
type WakeRegistration struct {
	Host                string `json:"host"`
	Claim               string `json:"claim"`
	ChatID              string `json:"chat_id"`
	ExpectedJobRevision int64  `json:"expected_job_revision"`
}

func (r WakeRegistration) Valid() bool {
	return Token(r.Host, 253) && Token(r.Claim, 128) && ValidChatID(r.ChatID) && r.ExpectedJobRevision > 0
}

type Finish struct {
	Host          string `json:"host"`
	Claim         string `json:"claim"`
	ChatID        string `json:"chat_id,omitempty"`
	Reason        string `json:"reason,omitempty"`
	StartedModel  string `json:"started_model,omitempty"`
	StartedEffort string `json:"started_effort,omitempty"`
}

func (f Finish) Valid() bool {
	if !Token(f.Host, 253) || !Token(f.Claim, 128) || f.ChatID != "" && !ValidChatID(f.ChatID) ||
		!StartedSettings(f.StartedModel, f.StartedEffort) {
		return false
	}
	switch f.Reason {
	case "":
		return f.ChatID != ""
	case "directory_unavailable", ProjectCheckoutMissing:
		return f.ChatID == ""
	case "launch_unconfirmed", SettingsMismatch:
		return true
	}
	return false
}

// StartedSettings accepts the bounded values a runtime reported, or blanks.
func StartedSettings(model, effort string) bool {
	return (model == "" || option(model, 128)) && (effort == "" || option(effort, 32))
}

func Token(value string, max int) bool {
	return value != "" && len(value) <= max && strings.IndexFunc(value, func(r rune) bool {
		return !asciiAlnum(r) && r != '.' && r != '_' && r != '-' && r != ':'
	}) < 0
}

func asciiAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// Provider option values are literal arguments, including model IDs with
// provider-specific suffixes. A leading dash could instead select a CLI flag.
func option(value string, max int) bool {
	return text(value, max, false) && strings.TrimSpace(value) == value && !strings.HasPrefix(value, "-")
}

func text(value string, max int, multiline bool) bool {
	return (multiline || value != "") && len(value) <= max && utf8.ValidString(value) && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t'))
	}) < 0
}
