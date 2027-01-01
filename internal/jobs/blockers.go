package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

func invalidBlocker(message string) error {
	return core.Fail("invalid_job_blocker", message, http.StatusBadRequest)
}

func readBlockers(ctx context.Context, tx *sql.Tx, project, job string) ([]jobblocker.Entry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT b.id,b.kind,b.target_job,b.target_pull,b.target_worker,b.detail,b.target_command,b.target_host,b.deadline_unix,b.since_revision,
		COALESCE((SELECT q.id FROM job_questions q WHERE q.project_id=b.project_id AND q.job_id=b.job_id AND q.blocker_id=b.id),'')
		FROM job_typed_blockers b WHERE b.project_id=? AND b.job_id=? ORDER BY b.id LIMIT ?`, project, job, jobblocker.MaxReadableEntries+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []jobblocker.Entry{}
	for rows.Next() {
		var b jobblocker.Entry
		var deadline int64
		if err := rows.Scan(&b.ID, &b.Kind, &b.JobID, &b.PullNumber, &b.WorkerID, &b.Text, &b.CommandID, &b.Host, &deadline, &b.SinceRevision, &b.QuestionID); err != nil {
			return nil, err
		}
		if deadline > 0 {
			b.Until = time.Unix(deadline, 0).UTC().Format(time.RFC3339)
		}
		// Retained independent limits and the migrated wait may exceed the
		// write ceiling. Read bounded compatibility rows to allow recovery.
		if !b.Valid() || len(out) >= jobblocker.MaxReadableEntries {
			return nil, core.Fail("storage_unavailable", "Stored job blockers are unavailable.", 500)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func jobBlockerRepository(ctx context.Context, tx *sql.Tx, j job, in jobblocker.Input) (int64, error) {
	switch in.Kind {
	case jobblocker.Job, jobblocker.Changed:
		blocker, err := readJob(ctx, tx, j.ProjectID, in.JobID)
		if err != nil {
			var failure *core.Error
			if errors.As(err, &failure) && failure.Code == "not_found" {
				return 0, invalidBlocker("Use a prerequisite in this project.")
			}
			return 0, err
		}
		if in.Kind == jobblocker.Changed && in.SinceRevision != blocker.Revision {
			return 0, core.Fail("wait_target_changed", fmt.Sprintf("The job to watch is already at revision %d. Read it before waiting.", blocker.Revision), http.StatusConflict)
		}
		if blocker.Status == "completed" {
			return 0, invalidBlocker("The prerequisite is already complete.")
		}
		var cycle bool
		err = tx.QueryRowContext(ctx, `WITH RECURSIVE reachable(id) AS (
			SELECT ? UNION SELECT b.target_job FROM reachable r JOIN job_typed_blockers b
			ON b.project_id=? AND b.job_id=r.id AND b.kind IN ('job','job_changed'))
			SELECT EXISTS(SELECT 1 FROM reachable WHERE id=?)`, in.JobID, j.ProjectID, j.ID).Scan(&cycle)
		if err == nil && cycle {
			return 0, invalidBlocker("The prerequisite would create a dependency cycle.")
		}
		return 0, err
	case jobblocker.PRMerged, jobblocker.CI:
		var repository int64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(github_repository_id,0) FROM projects WHERE id=?`, j.ProjectID).Scan(&repository)
		if err == nil && repository < 1 {
			return 0, invalidBlocker("Bind the project to its GitHub repository before adding a pull request blocker.")
		}
		return repository, err
	case jobblocker.Codex:
		var claimed bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_wake_locations WHERE project_id=? AND worker_id=? AND kind='codex')`, j.ProjectID, in.WorkerID).Scan(&claimed)
		if err != nil {
			return 0, err
		}
		if !claimed {
			return 0, invalidBlocker("Name a worker with a Codex wake location.")
		}
		fallthrough
	case jobblocker.Person:
		return 0, core.CheckActiveWorker(ctx, tx, j.ProjectID, in.WorkerID)
	default:
		return 0, nil
	}
}

func addJobBlocker(ctx context.Context, tx *sql.Tx, j job, before []jobblocker.Entry, in jobblocker.Input, id string) error {
	if j.Status == "completed" {
		return invalidBlocker("Reopen the job before adding a blocker.")
	}
	if in.Kind == jobblocker.Idea && (j.Status != "parked" || len(before) != 0) || slices.ContainsFunc(before, func(b jobblocker.Entry) bool { return b.Kind == jobblocker.Idea }) {
		return invalidBlocker("An idea is parked on its own. Clear it before adding a wait.")
	}
	if slices.ContainsFunc(before, func(b jobblocker.Entry) bool {
		return b.Target() == in || in.Kind == jobblocker.Changed && b.Kind == jobblocker.Changed && b.JobID == in.JobID || in.Kind == jobblocker.Date && b.Kind == jobblocker.Date || in.Kind == jobblocker.Command && b.CommandID == in.CommandID
	}) {
		return invalidBlocker("This blocker is already live.")
	}
	if len(before) >= jobblocker.MaxEntries {
		return invalidBlocker("A job can have up to twenty live blockers.")
	}
	repository, err := jobBlockerRepository(ctx, tx, j, in)
	if err != nil {
		return err
	}
	host, deadline := "", int64(0)
	if in.Kind == jobblocker.Date {
		t, _ := time.Parse(time.RFC3339, in.Until) // validated by Input.Valid
		deadline = t.Unix()
	}
	if in.Kind == jobblocker.Command {
		if host, err = commandHost(ctx, tx, j); err != nil {
			return err
		}
		deadline = time.Now().Unix() + int64(in.WaitSeconds)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO job_typed_blockers
		(project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail,target_command,target_host,deadline_unix,since_revision) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		j.ProjectID, j.ID, id, in.Kind, in.JobID, in.PullNumber, in.WorkerID, repository, in.Text, in.CommandID, host, deadline, in.SinceRevision)
	return err
}

func recordUnblockMessage(ctx context.Context, tx *sql.Tx, scope core.Scope, j job, resolution *jobblocker.Resolution) error {
	if j.WorkerID == "" {
		return nil
	}
	body := fmt.Sprintf("Job %s is ready. Its last blocker cleared. Read the job to resume.", j.ID)
	if resolution.Outcome == "pr_closed" || resolution.Outcome == "pr_merged_ci_unproven" {
		body = fmt.Sprintf("Job %s is ready for follow-up. Its PR closed before passing required CI was recorded. Read the job to decide what remains.", j.ID)
	}
	if resolution.Outcome == "job_changed" {
		body = fmt.Sprintf("Job %s is ready. Job %s changed. Read it to resume.", j.ID, resolution.Blocker.JobID)
	}
	if resolution.Outcome == "job_dropped" {
		body = fmt.Sprintf("Job %s is ready, but the job it waited for was dropped: %s. Read both to decide what remains.", j.ID, resolution.Evidence)
	}
	if resolution.Blocker.Kind == jobblocker.Command && resolution.Outcome != "cancelled" {
		body = commandEndedText(resolution) + fmt.Sprintf(" Job %s is ready. Read it to resume.", j.ID)
	}
	_, err := inbox.PublishControllerMessage(ctx, tx, scope, fmt.Sprintf("job-unblocked:%s:%d", j.ID, j.Revision), j.WorkerID, body)
	return err
}

// hasOwnerWait reports a wait the creator or coordinator hears about. A question's
// own wait is not one: the user already has the question.
func hasOwnerWait(j job, entries []jobblocker.Entry) bool {
	return (j.Status == "active" || j.Status == "blocked") && slices.ContainsFunc(entries, func(b jobblocker.Entry) bool {
		return b.QuestionID == "" && (b.Kind == jobblocker.Person || b.Kind == jobblocker.Text)
	})
}

type blockerTarget struct {
	job, id string
}

func settleJobBlockers(ctx context.Context, tx *sql.Tx, scope core.Scope, config registration, predicate string, args []any, outcome, evidence string) error {
	rows, err := tx.QueryContext(ctx, `SELECT job_id,id FROM job_typed_blockers WHERE project_id=? AND `+predicate+` ORDER BY job_id,id`, append([]any{scope.ProjectID}, args...)...)
	if err != nil {
		return err
	}
	var targets []blockerTarget
	for rows.Next() {
		var target blockerTarget
		if err = rows.Scan(&target.job, &target.id); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, target)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, target := range targets {
		j, err := readJob(ctx, tx, scope.ProjectID, target.job)
		if err != nil {
			return err
		}
		request := editRequest{ExpectedRevision: j.Revision, ClearBlocker: &jobblocker.Clear{ID: target.id}}
		resolution := &jobblocker.Resolution{Outcome: outcome, Evidence: evidence}
		if _, err = applyJobChange(ctx, tx, scope, target.job, request, config, resolution); err != nil {
			return err
		}
	}
	return nil
}

func releaseDependents(ctx context.Context, tx *sql.Tx, scope core.Scope, completedID string, finish jobFinish, config registration) error {
	if finish.Dropped != nil {
		evidence := completedID
		if finish.Dropped.ReplacedBy != "" {
			evidence += ", replaced by job " + finish.Dropped.ReplacedBy
		}
		return settleJobBlockers(ctx, tx, scope, config, "kind='job' AND target_job=?", []any{completedID}, "job_dropped", evidence)
	}
	return settleJobBlockers(ctx, tx, scope, config, "kind='job' AND target_job=?", []any{completedID}, "job_completed", completedID)
}

func manualBlockerResolution(entry jobblocker.Entry, request jobblocker.Clear) (*jobblocker.Resolution, error) {
	if entry.QuestionID != "" {
		return nil, core.Fail("question_wait", "This wait belongs to question "+entry.QuestionID+". Accept its answer or withdraw the question; that clears the wait.", http.StatusConflict)
	}
	result := &jobblocker.Resolution{Blocker: entry, Outcome: "cleared", Evidence: request.Reason}
	if entry.Kind == jobblocker.Person {
		if strings.TrimSpace(request.Reason) == "" {
			return nil, invalidBlocker("Record the named person's answer when clearing this blocker.")
		}
		result.Outcome = "answered"
	} else if entry.Kind != jobblocker.Text {
		if strings.TrimSpace(request.Reason) == "" {
			return nil, invalidBlocker("Give a reason to cancel a blocker that clears automatically.")
		}
		result.Outcome = "cancelled"
	}
	return result, nil
}

// blockerPreviewSQL is correlated to a job row selected by a bounded read.
func blockerPreviewSQL(project, job string) string {
	return `COALESCE((SELECT CASE b.kind
	WHEN 'job_changed' THEN 'Waiting for a change to job '||b.target_job
    WHEN 'job' THEN 'Waiting for job '||b.target_job
	WHEN 'pr_merged' THEN 'Waiting for PR #'||b.target_pull||' to merge'
	WHEN 'ci' THEN 'Waiting for required CI on PR #'||b.target_pull
	WHEN 'date' THEN 'Waiting until '||strftime('%Y-%m-%dT%H:%M:%SZ',b.deadline_unix,'unixepoch')
    WHEN 'codex_usage' THEN 'Waiting for Codex usage for '||b.target_worker
    WHEN 'idea' THEN 'Idea'
    WHEN 'command' THEN 'Asleep until a command ends: '||b.detail
	ELSE b.detail END FROM job_typed_blockers b WHERE b.project_id=` + project + ` AND b.job_id=` + job + `
	ORDER BY CASE WHEN b.kind IN ('person','text') THEN 0 ELSE 1 END,b.id LIMIT 1),'')`
}
