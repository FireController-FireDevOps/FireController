package reviews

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

// ciWaitLifetime bounds how long an ended CI wait still claims the result.
const ciWaitLifetime = 24 * time.Hour

// CIResult is a PR head's settled CI, for messages only. It never changes the
// stored CI state, the merge gate or merge permission.
type CIResult struct {
	State string // success, failure, or empty while CI is not settled
	// Unchanged: the failure came from a new run on a head whose same
	// workflow had already passed, so no code changed in between.
	Unchanged bool
	// NoMachine names the jobs GitHub never gave a machine, when they are the
	// only reason CI did not pass.
	NoMachine []string
	// Answered lists workers whose open CI wait returns this result itself,
	// Waiting those whose open wait does not.
	Answered, Waiting []string
}

// The results a head can announce, each at most once. A run that only lacked a
// machine shares the kind of a failure without a code change: a later real
// failure or pass is still announced.
const (
	ciPassed          = "success"
	ciFailed          = "failure"
	ciFailedUnchanged = "failure_unchanged"
	ciPassedAgain     = "success_again"
)

type ciNotice struct {
	number                             int64
	head, base, baseRef, kind, mergeAs string
	result                             CIResult
	// before is when the result was announced, set only for a wait that
	// started after that.
	before time.Time
}

// dueCINotice picks the message a settled result still owes for this head, or
// "". A failure without a code change counts as one only against a pass
// announced for the same head and base; otherwise it is a real failure.
func dueCINotice(ctx context.Context, tx *sql.Tx, project string, number int64, head, base string, result CIResult) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT result,base_sha,sent_at FROM review_ci_results WHERE project_id=? AND pull_number=? AND head_sha=?`, project, number, head)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	announced := map[string]time.Time{}
	var passedBase string
	for rows.Next() {
		var kind, sha, sent string
		if err := rows.Scan(&kind, &sha, &sent); err != nil {
			return "", err
		}
		at, err := time.Parse(time.RFC3339Nano, sent)
		if err != nil {
			return "", err
		}
		announced[kind] = at
		if kind == ciPassed {
			passedBase = sha
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	kind := ""
	passedAt, passed := announced[ciPassed]
	switch {
	case result.State == ciFailed && len(result.NoMachine) > 0:
		kind = ciFailedUnchanged
	// A missing machine before the first pass is not a subsequent failure.
	case result.State == ciPassed && passed && announced[ciFailedUnchanged].After(passedAt):
		kind = ciPassedAgain
	case result.State == ciPassed:
		kind = ciPassed
	case result.State == ciFailed && result.Unchanged && passed && passedBase == base:
		kind = ciFailedUnchanged
	case result.State == ciFailed:
		kind = ciFailed
	}
	if _, sent := announced[kind]; sent {
		return "", nil
	}
	return kind, nil
}

// CIPassAnnounced reports whether this head's CI pass was already recorded
// against the same base.
func CIPassAnnounced(ctx context.Context, tx *sql.Tx, project string, number int64, head, base string) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_ci_results WHERE project_id=? AND pull_number=? AND head_sha=? AND base_sha=? AND result=?)`, project, number, head, base, ciPassed).Scan(&found)
	return found, err
}

// publishCINotice records the result and tells the first group that exists:
// every worker waiting on this head, else the PR's assigned worker, else the
// review queue owner. Unowned PRs stay quiet, like merge and close notices.
func publishCINotice(ctx context.Context, tx *sql.Tx, scope core.Scope, n ciNotice) error {
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `DELETE FROM review_ci_results WHERE project_id=? AND pull_number=? AND head_sha<>?`, scope.ProjectID, n.number, n.head); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_ci_results(project_id,pull_number,head_sha,result,base_sha,sent_at) VALUES(?,?,?,?,?,?)`, scope.ProjectID, n.number, n.head, n.kind, n.base, now.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	waiting, err := ciWaiters(ctx, tx, scope.ProjectID, n.number, n.head, now)
	if err != nil {
		return err
	}
	for _, worker := range n.result.Waiting {
		if !slices.Contains(waiting, worker) {
			waiting = append(waiting, worker)
		}
	}
	waiting = slices.DeleteFunc(waiting, func(worker string) bool { return slices.Contains(n.result.Answered, worker) })
	if len(waiting) == 0 && len(n.result.Answered) == 0 {
		worker, err := ReviewOwner(ctx, tx, scope.ProjectID, n.number)
		if err == nil && worker == "" {
			worker, err = inbox.RoleHolder(ctx, tx, scope.ProjectID, inbox.RoleReviewQueueOwner)
		}
		if err != nil || worker == "" {
			return err
		}
		waiting = []string{worker}
	}
	for _, worker := range waiting {
		if err := sendCINotice(ctx, tx, scope, n, worker); err != nil {
			return err
		}
	}
	if n.kind == ciPassed || n.kind == ciFailed {
		_, err = tx.ExecContext(ctx, `DELETE FROM review_ci_waits WHERE project_id=? AND pull_number=? AND head_sha=?`, scope.ProjectID, n.number, n.head)
	}
	return err
}

func sendCINotice(ctx context.Context, tx *sql.Tx, scope core.Scope, n ciNotice, worker string) error {
	var repository string
	if err := tx.QueryRowContext(ctx, `SELECT repository FROM projects WHERE id=?`, scope.ProjectID).Scan(&repository); err != nil {
		return err
	}
	at := fmt.Sprintf("PR #%d at head %s", n.number, n.head[:12])
	link := fmt.Sprintf("\nhttps://github.com/%s/pull/%d", repository, n.number)
	key := fmt.Sprintf("pr-ci:%s:%d:%s:%s", repository, n.number, n.head, n.kind)
	body := ""
	if n.kind == ciFailedUnchanged && len(n.result.NoMachine) > 0 {
		// Someone has to rerun it, so unlike the other this one wakes.
		names := strings.Join(n.result.NoMachine[:min(len(n.result.NoMachine), 5)], ", ")
		body = "CI did not finish on " + at + ". No test failed, but GitHub had no free machine for " + names + ". It has to be rerun. Another message follows with the result." + link
		_, err := inbox.PublishControllerMessageOnce(ctx, tx, scope, key, worker, body)
		return err
	}
	switch n.kind {
	case ciPassed:
		body = "CI passed on " + at + "." + mergeStateSentence(n.mergeAs) + link
	case ciFailed:
		body = "CI failed on " + at + "." + link
	case ciFailedUnchanged:
		body = "CI failed without a code change on " + at + ". This head had already passed; a new run of the same workflow then failed, for example after a title or description edit. It still blocks the merge. This message wakes nobody, and another follows if a rerun settles it." + link
	case ciPassedAgain:
		body = "CI passed again on " + at + ", after the failure without a code change." + link
	}
	if n.kind == ciPassed || n.kind == ciFailed {
		if !n.before.IsZero() {
			body += "\nThis result was announced at " + n.before.UTC().Format("2006-01-02 15:04") + " UTC, before your wait started. If CI is running again, another message follows when the outcome changes."
		}
		_, err := inbox.PublishControllerMessageOnce(ctx, tx, scope, key, worker, body)
		return err
	}
	return inbox.PublishBranchNotice(ctx, tx, scope, key, worker, body, inbox.NoticeCIUnchanged, n.baseRef, n.number, "", true)
}

// ciWaiters lists live workers whose CI wait on this head ended early.
func ciWaiters(ctx context.Context, tx *sql.Tx, project string, number int64, head string, now time.Time) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT w.worker_id,w.expires_at FROM review_ci_waits w WHERE w.project_id=? AND w.pull_number=? AND w.head_sha=?
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.worker_id) ORDER BY w.worker_id`, project, number, head)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var workers []string
	for rows.Next() {
		var worker, expires string
		if err := rows.Scan(&worker, &expires); err != nil {
			return nil, err
		}
		if at, err := time.Parse(time.RFC3339Nano, expires); err == nil && now.Before(at) {
			workers = append(workers, worker)
		}
	}
	return workers, rows.Err()
}

// RememberCIWait records that worker's CI wait on this head ended before CI
// settled, so the result comes as a message. A result already announced is sent
// at once, unless this worker has it; one from before the wait started says so,
// and the wait stays remembered for a later change. Only the current head of a
// queued open PR counts.
func RememberCIWait(ctx context.Context, tx *sql.Tx, scope core.Scope, worker string, number int64, head string, started time.Time) error {
	body, _, err := retainedTransferPullBody(ctx, tx, scope.ProjectID, number)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if body[1] != "open" || body[2] != head {
		return nil
	}
	now := time.Now().UTC()
	if _, err = tx.ExecContext(ctx, `DELETE FROM review_ci_waits WHERE project_id=? AND pull_number=? AND head_sha<>?`, scope.ProjectID, number, head); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT result,base_sha,sent_at FROM review_ci_results WHERE project_id=? AND pull_number=? AND head_sha=?`, scope.ProjectID, number, head)
	if err != nil {
		return err
	}
	var missed ciNotice
	passed := false
	var latest time.Time
	for rows.Next() {
		var kind, base, sent string
		if err = rows.Scan(&kind, &base, &sent); err != nil {
			break
		}
		passed = passed || kind == ciPassed
		if at, parseErr := time.Parse(time.RFC3339Nano, sent); parseErr == nil && !at.Before(latest) {
			latest = at
			missed = ciNotice{number: number, head: head, base: base, baseRef: body[3].(string), kind: kind, mergeAs: metadataMergeState(body[12], "open")}
		}
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return err
	}
	if missed.kind == ciFailedUnchanged && !passed {
		missed.result.NoMachine = []string{"one of its jobs"} // names are not kept
	}
	if missed.kind != "" {
		old := latest.Before(started)
		if old {
			missed.before = latest
		}
		if err = sendCINotice(ctx, tx, scope, missed, worker); err != nil || !old && (missed.kind == ciPassed || missed.kind == ciFailed) {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO review_ci_waits(project_id,pull_number,head_sha,worker_id,expires_at) VALUES(?,?,?,?,?)
 ON CONFLICT(project_id,pull_number,head_sha,worker_id) DO UPDATE SET expires_at=excluded.expires_at`, scope.ProjectID, number, head, worker, now.Add(ciWaitLifetime).Format(time.RFC3339Nano))
	return err
}

// ForgetCIWait drops a remembered wait once a later wait returned the result.
func ForgetCIWait(ctx context.Context, tx *sql.Tx, scope core.Scope, worker string, number int64, head string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM review_ci_waits WHERE project_id=? AND pull_number=? AND head_sha=? AND worker_id=?`, scope.ProjectID, number, head, worker)
	return err
}

// forgetCI drops a merged or closed PR's waits, announced results and the note
// that only the review gate failed.
func forgetCI(ctx context.Context, tx *sql.Tx, project string, number int64) error {
	for _, table := range []string{"review_ci_waits", "review_ci_results", "review_ci_gate_only_failures"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE project_id=? AND pull_number=?`, project, number); err != nil {
			return err
		}
	}
	return nil
}
