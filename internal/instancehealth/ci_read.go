package instancehealth

import (
	"fmt"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const ciReadKind = "ci_read_failed"

// ciReadFailures reports each cause that keeps FireController from reading
// required CI, once however many PRs it hits. The reader is FireController's
// own, so operations hears it (alerts rule 2). It clears by itself once no PR
// is still failing for that cause.
func ciReadFailures(now time.Time, read func(time.Time) ([]reviewprovider.CIReadFault, bool)) finding {
	faults, settled := read(now)
	f := finding{kind: ciReadKind, ok: true}
	if !settled {
		// Just after a restart nothing has been read yet. Keep open issues
		// until a still-broken reader has had time to fail again.
		f.resolveOnly = map[string]bool{}
	}
	for _, fault := range faults {
		pulls := "1 PR"
		if fault.Pulls != 1 {
			pulls = fmt.Sprintf("%d PRs", fault.Pulls)
		}
		f.problems = append(f.problems, observation{kind: ciReadKind, subject: fault.Cause, severity: "warning", escalate: time.Hour, detail: fmt.Sprintf(
			"FireController has not been able to read required CI for %s in %s since %s UTC (%s, %d reads in a row each). Their CI shows as unverified and the merge gate approves none of them until a read works.",
			pulls, strings.Join(fault.Repositories, ", "), fault.Since.UTC().Format("15:04"), fault.Cause, reviewprovider.CIReadFaultStreak)})
	}
	return f
}
