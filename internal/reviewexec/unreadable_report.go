package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// unreadableQuiet is how long a PR must go without a record that cannot be
// read before its health issue clears.
const unreadableQuiet = 20 * time.Minute

// UnreadableReport is what the health monitor needs to know about damaged
// review records.
type UnreadableReport struct {
	// Holds wait for the coordinator or a manager.
	Holds []RecordHold
	// Clean lists the asked-about PRs that nothing holds any more.
	Clean []UnreadableReview
}

// Subject is the health issue subject of a PR's unreadable records.
func (r UnreadableReview) Subject() string {
	return fmt.Sprintf("%s%s/%d", unreadableSubject, r.ProjectID, r.PullNumber)
}

func parseUnreadableSubject(subject string) (UnreadableReview, bool) {
	rest, found := strings.CutPrefix(subject, unreadableSubject)
	project, number, ok := strings.Cut(rest, "/")
	pull, err := strconv.ParseInt(number, 10, 64)
	return UnreadableReview{ProjectID: project, PullNumber: pull}, found && ok && err == nil && identifier.MatchString(project) && pull >= 0
}

// seenUnreadable remembers when a PR last had a record that could not be read.
// The caller holds unreadableMu.
func (e *Engine) seenUnreadable(project string, pull int64, now time.Time) {
	for known, at := range e.unreadableSeen {
		if now.Sub(at) > unreadableQuiet {
			delete(e.unreadableSeen, known)
		}
	}
	if e.unreadableSeen == nil {
		e.unreadableSeen = map[UnreadableReview]time.Time{}
	}
	e.unreadableSeen[UnreadableReview{ProjectID: project, PullNumber: pull}] = now
}

// ReportUnreadable diagnoses every damaged record that holds something, and
// the PRs whose health issue is open. subjects may name other issues too.
func (e *Engine) ReportUnreadable(ctx context.Context, subjects []string) (UnreadableReport, error) {
	var report UnreadableReport
	holds, err := e.RecordHolds(ctx, "")
	if err != nil {
		return report, err
	}
	held := map[UnreadableReview]bool{}
	for _, hold := range holds {
		held[UnreadableReview{ProjectID: hold.ProjectID, PullNumber: hold.PullNumber}] = true
		if !hold.SettlesByItself {
			report.Holds = append(report.Holds, hold)
		}
	}
	for _, subject := range subjects {
		review, ok := parseUnreadableSubject(subject)
		if !ok || held[review] {
			continue
		}
		e.unreadableMu.Lock()
		_, recent := e.unreadableSeen[review]
		recent = recent && time.Since(e.unreadableSeen[review]) < unreadableQuiet ||
			e.sweepStarted.IsZero() || time.Since(e.sweepStarted) < unreadableQuiet
		e.unreadableMu.Unlock()
		if recent {
			continue
		}
		clean := false
		if err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
			clean, err = mergeReadable(ctx, tx, review)
			return err
		}); err != nil {
			return report, err
		}
		if clean {
			report.Clean = append(report.Clean, review)
		}
	}
	return report, nil
}

// mergeReadable reports whether the merge check can read everything it needs
// about a PR. One that left the queue, or was merged or closed, needs nothing.
func mergeReadable(ctx context.Context, tx *sql.Tx, review UnreadableReview) (bool, error) {
	project, _, err := readMergeGateProject(ctx, tx, review.ProjectID)
	var refusal *core.Error
	if errors.As(err, &refusal) && refusal.Status < 500 {
		return true, nil // No reviews are set up any more.
	}
	if err == nil && review.PullNumber != 0 {
		var open bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND c.number=? AND v.state='open')`, review.ProjectID, review.PullNumber).Scan(&open); err != nil {
			return false, err
		}
		if !open {
			return true, nil
		}
		_, err = sourceObligationCount(ctx, tx, review.ProjectID, review.PullNumber)
		if err == nil {
			_, _, err = incomingRoutePolicyFacts(ctx, tx, review.ProjectID, review.PullNumber)
		}
		for _, channel := range []string{"cli", "hosted"} {
			if err == nil {
				_, err = channelProgress(ctx, tx, review.ProjectID, project.RepositoryID, review.PullNumber, channel)
			}
		}
	}
	lost, err := damagedRecord(ctx, err)
	return !lost && err == nil, err
}
