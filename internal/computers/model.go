// Package computers holds the readings a wake helper sends about the computer
// it runs on, and decides what FireController does about them. It is shared by
// the server, its clients and the helper, and does no I/O.
// See docs/computer-health.md.
package computers

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

// States of a computer. Quiet means its readings stopped without a goodbye;
// off means its helper said it was stopping.
const (
	OK    = "ok"
	Tight = "tight"
	Worse = "worse"
	Quiet = "quiet"
	Off   = "off"
)

const (
	maxUsers   = 3
	maxGroups  = 3
	maxAnswers = 64
	maxEvents  = 20
)

// User is one program, or one agent chat with everything it started. It never
// carries a command line, which can hold secrets.
type User struct {
	Program  string `json:"program"`
	MemoryMB int64  `json:"memory_mb"`
	ChatKind string `json:"chat_kind,omitempty"`
	ChatID   string `json:"chat_id,omitempty"`
}

// Group is a memory group with its own limit that the agent chats run in. It
// can stall at its limit while the computer still has memory free.
type Group struct {
	Name         string  `json:"name"`
	MemoryMB     int64   `json:"memory_mb"`
	LimitMB      int64   `json:"limit_mb"`
	StallPercent float64 `json:"stall_percent"`
	// LimitHits counts how often it was held back since the last reading.
	LimitHits int64 `json:"limit_hits"`
}

// Reading is one look at the environment the helper runs in. StallPercent is
// the share of the last minute in which everything waited for memory; it is
// absent where the system does not measure it.
type Reading struct {
	Name          string   `json:"name"`
	MemoryTotalMB int64    `json:"memory_total_mb"`
	MemoryFreeMB  int64    `json:"memory_free_mb"`
	StallPercent  *float64 `json:"stall_percent,omitempty"`
	DiskTotalMB   int64    `json:"disk_total_mb"`
	DiskFreeMB    int64    `json:"disk_free_mb"`
	Users         []User   `json:"users"`
	Groups        []Group  `json:"groups"`
}

// Answer says whether the helper could pass an ask to a working chat.
type Answer struct {
	ID   string `json:"id"`
	Told bool   `json:"told"`
}

// Report is what the helper sends. Stopping is its goodbye.
type Report struct {
	ClaudeResets *ExpectedResets `json:"claude_expected,omitempty"`
	CodexResets  *ExpectedResets `json:"codex_expected,omitempty"`
	// "*" accepts all routines. "?" asks for the current routine. Echo only a routine
	// that this helper wakes with a stored prompt.
	UsageRoutine string       `json:"usage_routine,omitempty"`
	Claude       *ClaudeUsage `json:"claude,omitempty"`
	Codex        *CodexUsage  `json:"codex,omitempty"`
	Session      string       `json:"codex_session,omitempty"` // random per login, private to the helper and server
	Host         string       `json:"host"`
	Reading      Reading      `json:"reading"`
	Stopping     bool         `json:"stopping,omitempty"`
	Answers      []Answer     `json:"answers"`
}

// Ask is a message for one chat on the computer. The helper passes it on only
// if that chat is working, and answers with the ID in its next report.
type Ask struct {
	ID       string `json:"id"`
	ChatKind string `json:"chat_kind"`
	ChatID   string `json:"chat_id"`
	Text     string `json:"text"`
}

// Order is the reply to a report.
type Order struct {
	UsageRoutine string `json:"usage_routine,omitempty"`
	State        string `json:"state"`
	Asks         []Ask  `json:"asks"`
}

// Event is one line of a computer's recent history.
type Event struct {
	At    string `json:"at"`
	State string `json:"state"`
	Saw   string `json:"saw"`
	Did   string `json:"did"`
}

// Computer is what the page and agents see.
type Computer struct {
	ClaudeResets   *ExpectedResets `json:"claude_expected,omitempty"`
	CodexResets    *ExpectedResets `json:"codex_expected,omitempty"`
	Claude         *ClaudeUsage    `json:"claude,omitempty"`
	Codex          *CodexUsage     `json:"codex,omitempty"`
	HoldUntil      int64           `json:"hold_until,omitempty"`
	WaitingWorkers []string        `json:"waiting_workers,omitempty"`
	Host           string          `json:"host"`
	Name           string          `json:"name"`
	State          string          `json:"state"`
	Since          string          `json:"since"`
	SeenAt         string          `json:"seen_at"`
	StepsOn        bool            `json:"steps_on"`
	Reading        Reading         `json:"reading"`
	Events         []Event         `json:"events"`
}

type List struct {
	ProjectID string     `json:"project_id"`
	Items     []Computer `json:"items"`
}

func label(value string, max int) bool {
	return value != "" && len(value) <= max && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

func percent(value float64) bool { return value >= 0 && value <= 100 }

const maxMB = 1 << 40

func megabytes(values ...int64) bool {
	for _, value := range values {
		if value < 0 || value > maxMB {
			return false
		}
	}
	return true
}

func (r Reading) Valid() bool {
	if !label(r.Name, 300) || !megabytes(r.MemoryTotalMB, r.MemoryFreeMB, r.DiskTotalMB, r.DiskFreeMB) ||
		r.MemoryTotalMB == 0 || r.MemoryFreeMB > r.MemoryTotalMB || r.DiskFreeMB > r.DiskTotalMB ||
		r.StallPercent != nil && !percent(*r.StallPercent) || r.Users == nil || r.Groups == nil ||
		len(r.Users) > maxUsers || len(r.Groups) > maxGroups {
		return false
	}
	for _, user := range r.Users {
		if !label(user.Program, 64) || !megabytes(user.MemoryMB) || (user.ChatKind == "") != (user.ChatID == "") ||
			user.ChatKind != "" && (user.ChatKind != "codex" && user.ChatKind != "claude" || !workerspawn.Token(user.ChatID, 200)) {
			return false
		}
	}
	for _, group := range r.Groups {
		if !label(group.Name, 128) || !megabytes(group.MemoryMB, group.LimitMB) || group.LimitMB == 0 || !percent(group.StallPercent) || group.LimitHits < 0 {
			return false
		}
	}
	return true
}

func validRoutine(id string) bool {
	return id == "" || strings.HasPrefix(id, "trig_") && workerspawn.Token(id, 200)
}

func (r Report) Valid() bool {
	if r.UsageRoutine != "*" && r.UsageRoutine != "?" && !validRoutine(r.UsageRoutine) {
		return false
	}
	if !r.ClaudeResets.Valid() || !r.CodexResets.Valid() || r.CodexResets != nil && r.Codex == nil {
		return false
	}
	if r.Claude != nil && !r.Claude.Valid() {
		return false
	}
	if r.Codex != nil && (!r.Codex.Valid() || !workerspawn.Token(r.Session, 64)) || r.Codex == nil && r.Session != "" {
		return false
	}
	if !workerspawn.Token(r.Host, 253) || !r.Reading.Valid() || r.Answers == nil || len(r.Answers) > maxAnswers {
		return false
	}
	for _, answer := range r.Answers {
		if !workerspawn.Token(answer.ID, 128) {
			return false
		}
	}
	return true
}

func (o Order) Valid() bool {
	if !validRoutine(o.UsageRoutine) {
		return false
	}
	if o.State != OK && o.State != Tight && o.State != Worse && o.State != Off || o.Asks == nil || len(o.Asks) > maxAnswers {
		return false
	}
	for _, ask := range o.Asks {
		if !workerspawn.Token(ask.ID, 128) || ask.ChatKind != "codex" && ask.ChatKind != "claude" || !workerspawn.Token(ask.ChatID, 200) || ask.Text == "" || len(ask.Text) > 2000 {
			return false
		}
	}
	return true
}
