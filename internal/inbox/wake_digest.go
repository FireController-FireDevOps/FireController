package inbox

import (
	"fmt"
	"strings"
	"time"
)

type WakeDigestEntry struct {
	CreatedAt time.Time `json:"created_at"`
	Sender    string    `json:"sender"`
	Preview   string    `json:"preview"`
	Notices   int       `json:"notices,omitempty"`
}

// wakeBranchesHeader asks for the digest's branches line. Older wake helpers
// refuse fields they don't know and would hold the wake.
const wakeBranchesHeader = "X-FC-Wake-Branches"

type WakeDigest struct {
	OpenQuestions int               `json:"open_questions,omitempty"`
	Pending       int               `json:"pending"`
	OverHour      int               `json:"over_hour"`
	Oldest        *WakeDigestEntry  `json:"oldest,omitempty"`
	Repeated      []WakeDigestEntry `json:"repeated,omitempty"`
	Branches      string            `json:"branches,omitempty"`
	// The project's reminder cadence, so host helpers remind on the same
	// schedule as the server.
	ReminderFirstSeconds int `json:"reminder_first_seconds,omitempty"`
	ReminderEverySeconds int `json:"reminder_every_seconds,omitempty"`
}

// SummaryLine is the first digest line shown by the wake helper and inbox list.
func (d WakeDigest) SummaryLine(now time.Time) string {
	line := fmt.Sprintf("%d pending, %d over 1h", d.Pending, d.OverHour)
	if d.OpenQuestions == 1 {
		line += ", 1 open question"
	} else if d.OpenQuestions > 1 {
		line += fmt.Sprintf(", %d open questions", d.OpenQuestions)
	}
	if d.Oldest != nil {
		age := max(now.Sub(d.Oldest.CreatedAt), 0)
		if age >= time.Hour {
			line += fmt.Sprintf(", oldest %dh", age/time.Hour)
		} else {
			line += fmt.Sprintf(", oldest %dm", age/time.Minute)
		}
		line += " from " + d.Oldest.PreviewLine()
	}
	if d.Branches != "" {
		line += " · " + d.Branches
	}
	if d.OpenQuestions != 0 {
		line += " · Reply or close as obsolete with a reason."
	}
	return line
}

// PreviewLine quotes the excerpt and includes a count for repeated notices.
func (e WakeDigestEntry) PreviewLine() string {
	sender := strings.Join(strings.Fields(e.Sender), " ")
	if e.Notices > 1 {
		sender += fmt.Sprintf(" (%d notices)", e.Notices)
	}
	return fmt.Sprintf("%s: %q", sender, e.Preview)
}
