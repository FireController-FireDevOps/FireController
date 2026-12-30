package instancehealth

import (
	"fmt"
	"time"
)

const githubLimitSubject = "github_core_limit"

// githubLimit reports the controller's GitHub login out of hourly requests.
// While it lasts, CI reads, reviews and the merge gate wait, so operators
// hear once; the issue clears by itself after the reset.
func githubLimit(now time.Time, limit func(time.Time) (since, until time.Time, ok bool)) finding {
	f := finding{kind: "overload", ok: true, resolveOnly: map[string]bool{githubLimitSubject: true}}
	since, until, limited := limit(now)
	if !limited {
		return f
	}
	f.problems = append(f.problems, observation{kind: "overload", subject: githubLimitSubject, severity: "warning", detail: fmt.Sprintf(
		"GitHub's hourly request allowance for the controller's login ran out at %s UTC; GitHub reads resume at %s UTC. CI, reviews and the merge gate wait until then. The login may be shared with agents' gh, so look for bulk reads there.",
		since.UTC().Format("15:04"), until.UTC().Format("15:04"))})
	return f
}
