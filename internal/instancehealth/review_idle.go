package instancehealth

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

const (
	reviewIdleKind     = "review_blocked"
	reviewIdleAfter    = time.Hour
	reviewIdleCIReason = "address failing required CI"
)

// reviewIdleFacts must come from a complete, bounded read of authoritative
// review obligations. The clock runs from the oldest outstanding item, or from
// the owner's queue assignment if later. Owner activity that leaves the item
// outstanding (a hand-off, a route, a reply, a new review request, a restack)
// is not progress and never restarts it: only clearing the item does.
type reviewIdleFacts struct {
	known                               bool
	project, projectName, head, owner   string
	repository, pull                    int64
	paused, draft, closed               bool
	undecided, missingFix, incomingDebt int
	currentRequiredCIFailed             bool
	actionableSince, ownerAssignedAt    time.Time
}

// reviewIdleObservation is deliberately not a detector: callers must establish
// the owning scope, eligibility baseline, and activity before invoking it.
// A false evaluated result says to keep an existing issue until facts are
// known; an evaluated nil result says this episode no longer warrants a notice.
func reviewIdleObservation(now time.Time, f reviewIdleFacts) (problem *observation, evaluated bool) {
	if !f.known || f.project == "" || f.repository <= 0 || f.pull <= 0 || len(f.head) != 40 {
		return nil, false
	}
	debt := f.undecided > 0 || f.missingFix > 0 || f.incomingDebt > 0
	if f.paused || ((f.draft || f.closed) && !debt) ||
		(!debt && !f.currentRequiredCIFailed) {
		return nil, true
	}
	if f.actionableSince.IsZero() || f.actionableSince.After(now) || f.ownerAssignedAt.After(now) {
		return nil, false
	}
	since := f.actionableSince
	if f.ownerAssignedAt.After(since) {
		since = f.ownerAssignedAt
	}
	if now.Sub(since) < reviewIdleAfter {
		return nil, true
	}

	var reasons []string
	if f.undecided > 0 {
		reasons = append(reasons, fmt.Sprintf("decide findings (%d)", f.undecided))
	}
	if f.missingFix > 0 {
		reasons = append(reasons, fmt.Sprintf("record outstanding fixes (%d)", f.missingFix))
	}
	if f.incomingDebt > 0 {
		reasons = append(reasons, fmt.Sprintf("handle incoming findings (%d)", f.incomingDebt))
	}
	if f.currentRequiredCIFailed && !f.draft && !f.closed {
		reasons = append(reasons, reviewIdleCIReason)
	}
	name := f.projectName
	if name == "" {
		name = f.project
	}
	// The onset is stable while the same items stay outstanding, so the
	// detail does not churn; the reader sees how long the work has waited.
	waiting := fmt.Sprintf(" Oldest item outstanding since %s UTC.", f.actionableSince.UTC().Format("2 Jan 15:04"))
	if f.owner == "" {
		// Nobody to remind: an unowned row goes straight to the stuck work
		// line and is never a notice, health issue or push. Its subject
		// carries the project because unowned rows have no project_id.
		return &observation{
			kind: reviewIdleKind, subject: fmt.Sprintf("%s%s #%d", reviewUnownedPrefix, f.project, f.pull),
			severity: "warning",
			detail:   fmt.Sprintf("%s PR #%d at %s needs attention and has no review owner: %s.%s", short(name, 120), f.pull, f.head[:12], strings.Join(reasons, "; "), waiting),
		}, true
	}
	// One episode per PR and owner. The head is deliberately not part of
	// it: a restack or retarget leaves the same findings outstanding, so it
	// must not reopen the wait as new and restart the reminder schedule.
	digest := sha256.Sum256(fmt.Appendf(nil, "%q:%d:%d:%q", f.project, f.repository, f.pull, f.owner))
	return &observation{
		kind: reviewIdleKind, subject: fmt.Sprintf("owner-idle PR #%d %x", f.pull, digest),
		severity: "warning", project: f.project, recipient: f.owner,
		detail: fmt.Sprintf("%s PR #%d at %s still needs attention: %s.%s", short(name, 120), f.pull, f.head[:12], strings.Join(reasons, "; "), waiting),
	}, true
}
