package instancehealth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A workflow whose newest scheduled run is older than this no longer runs on
// a schedule: the longest usual cron interval is a month.
const scheduleRetired = 35 * 24 * time.Hour

// A scheduled workflow often runs weekly, so its owner is reminded daily and
// at most maxReminders times, not on the four-hour cadence of a red branch.
const scheduledReminder = reminderInterval

// scheduledSubject names one scheduled workflow on a watched branch. A branch
// name cannot hold a space, so it never equals a branch subject.
func scheduledSubject(project, branch, file string) string {
	return branchSubject(project, branch) + " " + file
}

func scheduledIssue(issue Issue) bool {
	return issue.Kind == branchCIKind && strings.Count(issue.Subject, " ") == 2
}

// scheduledCI adds one problem per workflow whose newest finished scheduled
// run on a watched branch failed. Push CI does not cover these runs: FireMUD's
// weekly security scan failed 20 weeks running and told nobody (22 Dec 2026).
// open holds the subjects already alerted. One stays open while GitHub cannot
// be read, while a new run is going, or when frequent schedules pushed its
// workflow off the page that is read.
func (m *Monitor) scheduledCI(ctx context.Context, w core.ProjectBranchWatch, branch, coordinator string, open []string, f *finding) {
	prefix := branchSubject(w.ProjectID, branch) + " "
	keepOpen := func() {
		for _, subject := range open {
			if strings.HasPrefix(subject, prefix) {
				f.keep[subject] = true
			}
		}
	}
	reader := m.config.BranchCI(ctx, w.ProjectID)
	if reader == nil || w.RepositoryID <= 0 || ctx.Err() != nil {
		keepOpen()
		return
	}
	page, err := reader.ScheduledRuns(ctx, w.Repository, w.RepositoryID, branch)
	if err != nil {
		keepOpen()
		return
	}
	cutoff := m.config.Now().Add(-scheduleRetired)
	if !page.Complete && (len(page.Runs) == 0 || page.Runs[len(page.Runs)-1].CreatedAt.After(cutoff)) {
		keepOpen()
	}
	judged := map[string]bool{}
	for _, run := range page.Runs {
		if judged[run.File] || run.CreatedAt.Before(cutoff) {
			continue
		}
		subject := scheduledSubject(w.ProjectID, branch, run.File)
		if run.Status != "completed" {
			judged[run.File] = true
			f.keep[subject] = true
			continue
		}
		switch run.Conclusion {
		case "success":
			judged[run.File] = true
			delete(f.keep, subject)
		case "failure", "timed_out", "startup_failure":
			judged[run.File] = true
			delete(f.keep, subject)
			settled, err := reader.ScheduleSettled(ctx, w.Repository, w.RepositoryID, branch, run.File, run.CreatedAt)
			if err != nil {
				f.keep[subject] = true
				continue
			}
			if settled {
				continue
			}
			o := observation{kind: branchCIKind, subject: subject, severity: "warning", detail: scheduledDetail(w, branch, run)}
			if coordinator != "" {
				o.project, o.recipient = w.ProjectID, coordinator
			}
			f.problems = append(f.problems, o)
		}
		// A cancelled or skipped run says nothing; the one before it decides.
	}
}

func scheduledDetail(w core.ProjectBranchWatch, branch string, run reviewprovider.ScheduledRun) string {
	return fmt.Sprintf("%s: the scheduled workflow %s failed on %s on %s. %s", w.ProjectName, short(run.Name, 100), branch, run.CreatedAt.UTC().Format("2 Jan 2006"), run.Link)
}
