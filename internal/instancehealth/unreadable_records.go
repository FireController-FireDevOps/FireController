package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// unreadableRecords turns damaged review records that need someone into one
// issue per PR, or per project for its settings, and clears the issues of the
// PRs that nothing holds any more. FireController's own repairs are reported
// by the review engine itself and clear the same way.
func (m *Monitor) unreadableRecords(ctx context.Context, scan issueScan) (finding, error) {
	f := finding{kind: "controller_fault", ok: true, resolveOnly: map[string]bool{}}
	open := map[string]Issue{}
	if err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		clear(open)
		issues, err := scan.open(ctx, tx, f.kind)
		for _, issue := range issues {
			open[issue.Subject] = issue
		}
		return err
	}); err != nil {
		return f, err
	}
	subjects := make([]string, 0, len(open))
	for subject := range open {
		subjects = append(subjects, subject)
	}
	report, err := m.config.UnreadableRecords(ctx, subjects)
	if err != nil {
		return f, err
	}
	for _, review := range report.Clean {
		f.resolveOnly[review.Subject()] = true
	}
	grouped := map[reviewexec.UnreadableReview][]reviewexec.RecordHold{}
	var order []reviewexec.UnreadableReview
	for _, hold := range report.Holds {
		review := reviewexec.UnreadableReview{ProjectID: hold.ProjectID, PullNumber: hold.PullNumber}
		if grouped[review] == nil {
			order = append(order, review)
		}
		grouped[review] = append(grouped[review], hold)
	}
	return f, m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		f.problems = nil
		for _, review := range order {
			var project string
			if err := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id=?`, review.ProjectID).Scan(&project); err != nil {
				return err
			}
			since := m.config.Now().UTC()
			if issue, found := open[review.Subject()]; found {
				since = parse(issue.FirstSeenAt)
			}
			backup, err := backupBefore(ctx, tx, since)
			if err != nil {
				return err
			}
			owner := ""
			if review.PullNumber != 0 {
				if owner, err = reviews.ReviewOwner(ctx, tx, review.ProjectID, review.PullNumber); err != nil {
					return err
				}
			}
			f.problems = append(f.problems, unreadableProblem(review, project, grouped[review], backup, owner))
		}
		return nil
	})
}

func unreadableProblem(review reviewexec.UnreadableReview, project string, holds []reviewexec.RecordHold, backup, owner string) observation {
	where, place := fmt.Sprintf("PR #%d of %s", review.PullNumber, short(project, 60)), "that PR's row on the Reviews page"
	list := fmt.Sprintf("review_record_holds (pull_number %d)", review.PullNumber)
	if review.PullNumber == 0 {
		where, place, list = short(project, 60), "the top of the Reviews page", "review_record_holds"
	}
	var problems, choices []string
	for _, hold := range holds {
		problems = append(problems, hold.Problem)
		for _, option := range hold.Actions {
			choices = append(choices, fmt.Sprintf("%s (%s): %s", option.Label, option.Action, option.Effect))
		}
	}
	steps := fmt.Sprintf("You don't have to wait for a FireController fix. What to do: read it with %s, choose, and send that choice with review_record_fix, its token and a reason; or press the button on %s. ", list, place)
	if backup != "" {
		steps += backup + " "
	}
	return observation{
		kind: "controller_fault", subject: review.Subject(), severity: "warning", escalate: reportEscalate,
		detail:           fmt.Sprintf("A saved review record of %s can't be read. %s Its coordinator or a manager can fix it on the Reviews page.", where, strings.Join(problems, " ")),
		coordinatorOf:    review.ProjectID,
		coordinatorSteps: steps + "Choices: " + strings.Join(choices, " "),
		toldWorker:       owner,
		toldBody:         fmt.Sprintf("FireController: a saved review record of PR #%d can't be read. %s The coordinator has been asked to fix this; you don't need to do anything.", review.PullNumber, strings.Join(problems, " ")),
	}
}

// backupBefore says which kept server backup is from before the damage.
func backupBefore(ctx context.Context, tx *sql.Tx, since time.Time) (string, error) {
	var created string
	err := tx.QueryRowContext(ctx, `SELECT created_at FROM managed_backup_bundles b WHERE state='retained' AND created_at<?
 AND NOT EXISTS(SELECT 1 FROM managed_backup_unusable u WHERE u.bundle_id=b.id) ORDER BY sequence DESC LIMIT 1`, stamp(since)).Scan(&created)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("A server backup from %s UTC, before this was noticed, is kept until it is put right.", parse(created).UTC().Format("2 Jan 15:04")), nil
}

// tellWorker sends one worker of the coordinator's project a note about an
// issue that its coordinator was asked to clear, once.
func tellWorker(ctx context.Context, tx *sql.Tx, issue Issue, project, worker, body string) error {
	coordinator, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
	if err != nil || coordinator == "" || worker == "" || worker == coordinator {
		return err
	}
	_, err = inbox.PublishHealthNoticeOnce(ctx, tx, core.Scope{ProjectID: project, PrincipalID: servicePrincipal}, "health:"+issue.ID+":worker:"+worker, worker, short(body, 2000), issue.ID)
	return err
}
