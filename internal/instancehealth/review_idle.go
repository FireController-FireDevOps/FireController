package instancehealth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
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

// copyStuckReviewToCoordinator sends the project's coordinator one copy of a
// review owner's first reminder, an hour after the opening notice. The owner
// may be waiting on the coordinator, who otherwise never hears (23 Dec 2026:
// #230's notices reached only its review worker). Never the opening notice,
// never a later reminder, and nothing when the owner is the coordinator. The
// caller sends this only while the condition is still open; its key makes a
// replay send nothing new, and a new stuck spell is a new issue.
func copyStuckReviewToCoordinator(ctx context.Context, tx *sql.Tx, issue Issue, now time.Time) error {
	if issue.Kind != reviewIdleKind || !strings.HasPrefix(issue.Subject, reviewIdlePrefix) || issue.ProjectID == "" {
		return nil
	}
	coordinator, err := inbox.RoleHolder(ctx, tx, issue.ProjectID, inbox.RoleCoordinator)
	if err != nil || coordinator == "" || coordinator == issue.Recipient {
		return err
	}
	body := short(fmt.Sprintf("FireController: a PR's review work is still waiting. Its review owner (%s) was told %s ago and has just been reminded. %s You are this project's coordinator: you get this once for this wait, in case the owner is waiting on you; the owner keeps the reminders. Condition %s.",
		issue.Recipient, duration(now.Sub(parse(issue.FirstSeenAt))), issue.Detail, issue.ID), 2000)
	_, err = inbox.PublishHealthNotice(ctx, tx, core.Scope{ProjectID: issue.ProjectID, PrincipalID: servicePrincipal}, "health:"+issue.ID+":reminder:1:coordinator", coordinator, body, issue.ID, true)
	return err
}
