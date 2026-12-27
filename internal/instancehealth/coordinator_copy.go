package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// Some operator issues can be cleared inside the project they happened in, but
// its coordinator is seldom an operator and never heard (24 Dec 2026: every
// unreadable FireMUD review went to FireController's coordinator only). The
// project's coordinator gets one message with the steps; reminders and phone
// alerts stay with the operators. It is withdrawn when the issue clears.

const hostedWaitSteps = "Check the original review on GitHub. If CodeRabbit finished, report the missing result to operations. Avoid requesting another review while this one is running."

// tellCoordinator sends one issue's steps to the project's coordinator, once
// per coordinator. It skips a coordinator who hears as an operator already, and
// the named worker, for a problem that worker cannot read about.
func tellCoordinator(ctx context.Context, tx *sql.Tx, ops operators, issue Issue, project, except, steps string) error {
	worker, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
	if err != nil || worker == "" || worker == except || project == ops.home && slices.Contains(ops.workers, worker) {
		return err
	}
	body := short(fmt.Sprintf("FireController: %s %s You get this once, as this project's coordinator, and it goes away by itself when the problem clears. If a step is refused, report that once with health_issue_report (kind controller_fault). Condition %s.", issue.Detail, steps, issue.ID), 2000)
	key := "health:" + issue.ID + ":coordinator:" + worker
	// The same open issue can go directly from waiting to needing a
	// settlement. The new steps must supersede the waiting message.
	if steps == hostedWaitSteps {
		key += ":waiting"
	}
	_, err = inbox.PublishHealthNoticeOnce(ctx, tx, core.Scope{ProjectID: project, PrincipalID: servicePrincipal}, key, worker, body, issue.ID)
	return err
}

// wakeSteps tells the coordinator how to reach a worker whose chat cannot be woken.
const wakeSteps = "Messages to that worker still arrive, but nothing wakes its chat. What to do: open the chat and have the worker read its inbox and claim its wake again (worker_wake_location_claim); the next wake that works clears this. If the chat is gone, move its open jobs to another worker (job_update) and stop the wakes (worker_wake_location_clear)."

func tellWakeCoordinator(ctx context.Context, tx *sql.Tx, ops operators, issue Issue) error {
	if issue.Kind != "wake_failed" && issue.Kind != "wake_stuck" {
		return nil
	}
	project, worker, found := strings.Cut(issue.Subject, "/")
	if !found {
		return nil
	}
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM workers WHERE project_id=? AND id=?`, project, worker).Scan(&name); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	issue.Detail = fmt.Sprintf("the worker %s (%s) can't be woken. %s", short(name, 100), worker, issue.Detail)
	return tellCoordinator(ctx, tx, ops, issue, project, worker, wakeSteps)
}

// unreadSteps tells the coordinator how to settle a review FireController
// could not read, or read only in part, without waiting for a fix.
func unreadSteps(attempt string) string {
	return fmt.Sprintf("You don't have to wait for a FireController fix. What to do: read CodeRabbit's comments with review_hosted_unread_read (attempt_id %s); record the findings that are missing with review_subagent_record and decide them as usual; then let the PR carry on with review_hosted_release. On the website: the PR's Attempts, \"Couldn’t read\".", attempt)
}

// cliEnded says whether FireController saw a CLI review's process end.
func cliEnded(now time.Time, ended string) string {
	if ended == "" {
		return "FireController did not see its process end, so it may still be running."
	}
	return "Its process ended " + ago(now, ended) + ", so nothing is still running."
}

// cliEndSteps tells the coordinator how to clear a CLI review whose result is
// incomplete, which depends on whether its process is known to have ended.
func cliEndSteps(operation string, ended bool) string {
	if ended {
		return fmt.Sprintf("What to do: read it with review_operation_read (operation_id %s), then settle it with review_attempt_settle: the settlement_target values, external_action_stopped true, and process_ended_at as the evidence_reference. The PR can then be reviewed again.", operation)
	}
	return fmt.Sprintf("What to do: don't settle it on a guess. Ask someone with access to the server to check that the review's process is gone, then settle it with review_attempt_settle (operation_id %s in review_operation_read gives the settlement_target values).", operation)
}

// withdrawCoordinatorCopies clears an issue's messages outside its own project.
func withdrawCoordinatorCopies(ctx context.Context, tx *sql.Tx, issue string) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox_attention SET inactive=1 WHERE operation_id=? AND kind='health' AND inactive=0
 AND project_id IN (SELECT project_id FROM project_roles WHERE role=?)`, issue, inbox.RoleCoordinator)
	return err
}
