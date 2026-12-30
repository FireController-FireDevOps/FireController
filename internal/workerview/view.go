// Package workerview describes the optional private management columns on workers.
package workerview

import "slices"

func Views() []string {
	return []string{"management", "finished", "blocked", "waiting", "quiet", "working", "free", "paused", "stopped", "assigned"}
}
func Valid(view string) bool { return slices.Contains(Views(), view) }

// Management describes recorded work. Connected is unknown after a restart
// until the service observes an agent request for this worker.
type Management struct {
	Group              string   `json:"group"`
	Active             int      `json:"active"`
	Blocked            int      `json:"blocked"`
	Parked             int      `json:"parked"`
	Quiet              int      `json:"quiet"`
	LastJobChange      string   `json:"last_job_change,omitempty"`
	LastContact        string   `json:"last_contact,omitempty"`
	Connection         string   `json:"connection"`
	Paused             bool     `json:"paused"`
	Roles              []string `json:"roles,omitempty"`
	WaitingOn          []string `json:"waiting_on,omitempty"`
	JobIDs             []string `json:"job_ids,omitempty"`
	PendingNotes       int      `json:"pending_notes"`
	NoteIDs            []string `json:"note_ids,omitempty"`
	MessagesToForward  int      `json:"messages_to_forward"`
	CanRetire          bool     `json:"can_retire"`
	RetirementBlockers []string `json:"retirement_blockers,omitempty"`
	ChatArchive        string   `json:"chat_archive"`
}

// ValidFor rejects responses to the wrong request and inconsistent clearance.
func (m Management) ValidFor(view string) bool {
	return Valid(m.Group) && m.Group != "management" && (view == "management" || view == m.Group) &&
		m.Active >= 0 && m.Blocked >= 0 && m.Parked >= 0 && m.Quiet >= 0 && m.Quiet <= m.Active &&
		m.PendingNotes >= 0 && m.MessagesToForward >= 0 && len(m.NoteIDs) == min(5, m.PendingNotes) &&
		len(m.JobIDs) == min(5, min(5, m.Active)+min(5, m.Blocked)+min(5, m.Parked)) &&
		(m.Connection == "unknown" || m.Connection == "connected" || m.Connection == "disconnected") &&
		(m.ChatArchive == "none" || m.ChatArchive == "wake_helper" || m.ChatArchive == "coordinator_notice") &&
		m.CanRetire == (len(m.RetirementBlockers) == 0) && (!m.CanRetire || m.PendingNotes == 0 && m.Active == 0 && m.Blocked == 0 && m.Parked == 0) &&
		(m.Group != "finished" || m.CanRetire && !m.Paused && len(m.Roles) == 0) && (m.Group != "blocked" || !m.CanRetire)
}
