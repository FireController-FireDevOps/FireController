package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// StuckWork is one of a project's own work waits that its readers should see
// on the project's page although it is not a health issue: it blocks the PR
// at the front of a queue and its owner has ignored several reminders, or its
// PR has no review owner at all (any queued PR, at once: nobody else would
// notice), or it is a quiet job, a missing worker startup or a stalled review.
// It is never shown in another project and never pushed.
type StuckWork struct {
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	PullNumber  int64  `json:"pull_number,omitempty"`
	JobID       string `json:"job_id,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Detail      string `json:"detail"`
	Since       string `json:"since"`
	Reminders   int    `json:"reminders"`
	Unowned     bool   `json:"unowned,omitempty"`

	Channel         string   `json:"channel,omitempty"`
	OperationID     string   `json:"operation_id,omitempty"`
	IssueID         string   `json:"issue_id,omitempty"`
	RelatedIssueIDs []string `json:"related_issue_ids,omitempty"`
}

// stuckWorkReminders is "ignored several reminders": the open notice plus
// this many reminders (an hour, then four-hourly: about nine hours).
const stuckWorkReminders = maxReminders

var stuckWorkPull = regexp.MustCompile(`#([0-9]{1,10}) `)

// stuckWorkProject finds an unowned row's project, which its subject carries.
var stuckWorkProject = regexp.MustCompile(`\bproject_[0-9a-f]{32}\b`)

// readStuckWork lists open owned waits past the reminder threshold whose PR
// is at the front of its queue, and unowned waits on any queued PR, for one
// project. Read-only and bounded.
func readStuckWork(ctx context.Context, tx *sql.Tx, project string) ([]StuckWork, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.project_id,i.subject,i.detail,i.first_seen_at,i.reminders FROM instance_health_issues i
 WHERE i.state='open' AND i.kind='review_blocked' AND (i.recipient<>'' AND i.reminders>=? OR i.recipient='')
 AND (i.project_id=? OR i.project_id='' AND instr(i.subject,?)>0) ORDER BY i.first_seen_at LIMIT 50`, stuckWorkReminders, project, project)
	if err != nil {
		return nil, err
	}
	var found []StuckWork
	for rows.Next() {
		var w StuckWork
		var subject string
		if err = rows.Scan(&w.ProjectID, &subject, &w.Detail, &w.Since, &w.Reminders); err != nil {
			rows.Close()
			return nil, err
		}
		if w.ProjectID == "" {
			w.Unowned, w.ProjectID = true, stuckWorkProject.FindString(subject)
		}
		if w.ProjectID != project {
			continue
		}
		match := stuckWorkPull.FindStringSubmatch(subject + " ")
		if match == nil {
			continue
		}
		if w.PullNumber, err = strconv.ParseInt(match[1], 10, 64); err != nil || w.PullNumber <= 0 {
			continue
		}
		found = append(found, w)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	out := []StuckWork{}
	queues := map[string]map[int64]queuedPull{}
	seen := map[string]bool{}
	for _, w := range found {
		key := w.ProjectID + "#" + strconv.FormatInt(w.PullNumber, 10)
		if seen[key] {
			continue // Several waits on one PR are one stuck line.
		}
		queue, ok := queues[w.ProjectID]
		if !ok {
			if queue, err = openQueuedPulls(ctx, tx, w.ProjectID); err != nil {
				return nil, err
			}
			queues[w.ProjectID] = queue
		}
		_, queued := queue[w.PullNumber]
		if w.Unowned && queued || frontOfQueue(queue, w.PullNumber) {
			if err = tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id=?`, w.ProjectID).Scan(&w.ProjectName); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return nil, err
			}
			seen[key] = true
			out = append(out, w)
		}
	}
	return appendStuckJobs(ctx, tx, out, project)
}

// readStuckReviewOperations projects open detector findings with retained typed
// review identity. Keep the underlying issues unchanged for triage and history.
func readStuckReviewOperations(ctx context.Context, tx *sql.Tx, issues []Issue, project string) ([]StuckWork, error) {
	type faultReference struct{ project, reference string }
	faults := map[faultReference][]string{}
	for _, issue := range issues {
		if issue.Kind != "controller_fault" || issue.State != "open" {
			continue
		}
		parts := strings.Split(issue.Subject, "/")
		if len(parts) != 3 || !entityIDPattern.MatchString(parts[0]) ||
			!strings.HasPrefix(parts[0], "project_") ||
			!entityIDPattern.MatchString(parts[1]) || !strings.HasPrefix(parts[1], "worker_") ||
			!referencePattern.MatchString(parts[2]) {
			continue // Automatic, unscoped, or malformed reports stay independent.
		}
		key := faultReference{parts[0], parts[2]}
		faults[key] = append(faults[key], issue.ID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT i.id,i.detail,i.first_seen_at,i.reminders,
  p.id,p.name,o.pull_number,o.channel,o.id,COALESCE(a.id,'')
 FROM instance_health_issues i
 JOIN review_operations o ON o.id=i.subject
 JOIN projects p ON p.id=o.project_id
 LEFT JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.project_id=o.project_id AND a.operation_id=o.id
 WHERE i.kind='stuck_review_operation' AND i.state='open' AND i.recipient=''
   AND o.pull_number>0 AND o.channel IN ('cli','hosted') AND p.id=?
   AND NOT EXISTS(SELECT 1 FROM project_archives archived WHERE archived.project_id=p.id)
 ORDER BY i.first_seen_at,i.id LIMIT 50`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StuckWork{}
	for rows.Next() {
		w := StuckWork{Kind: "stuck_review_operation"}
		var attemptID string
		if err = rows.Scan(&w.IssueID, &w.Detail, &w.Since, &w.Reminders, &w.ProjectID,
			&w.ProjectName, &w.PullNumber, &w.Channel, &w.OperationID, &attemptID); err != nil {
			return nil, err
		}
		w.RelatedIssueIDs = append(w.RelatedIssueIDs, faults[faultReference{w.ProjectID, w.OperationID}]...)
		if attemptID != "" {
			w.RelatedIssueIDs = append(w.RelatedIssueIDs, faults[faultReference{w.ProjectID, attemptID}]...)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func appendStuckJobs(ctx context.Context, tx *sql.Tx, out []StuckWork, project string) ([]StuckWork, error) {
	rows, err := tx.QueryContext(ctx, `WITH waits AS (
		SELECT kind,substr(subject,1,instr(subject,'/')-1) AS project,
		       substr(subject,instr(subject,'/')+1) AS resource, first_seen_at,reminders,recipient
		FROM instance_health_issues WHERE state='open' AND kind IN ('job_quiet','worker_startup_missing')
		AND substr(subject,1,instr(subject,'/')-1)=?
	)
	SELECT w.project,p.name,j.id,j.title,w.kind,w.first_seen_at,w.reminders,w.recipient=''
	FROM waits w JOIN projects p ON p.id=w.project
	LEFT JOIN worker_launches l ON l.project_id=w.project AND l.id=w.resource AND w.kind='worker_startup_missing'
	JOIN jobs j ON j.project_id=w.project AND j.id=CASE WHEN w.kind='job_quiet' THEN w.resource ELSE l.job_id END
	WHERE NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=w.project)
	ORDER BY w.first_seen_at,j.id LIMIT 50`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var work StuckWork
		var title string
		if err = rows.Scan(&work.ProjectID, &work.ProjectName, &work.JobID, &title,
			&work.Kind, &work.Since, &work.Reminders, &work.Unowned); err != nil {
			return nil, err
		}
		label := "No recent progress"
		if work.Kind == workerStartupKind {
			label = "Startup receipt missing"
		}
		work.Detail = fmt.Sprintf("%s: %s.", title, label)
		out = append(out, work)
	}
	return out, rows.Err()

}

type queuedPull struct {
	base     string
	branches *reviews.PullBranches
}

// openQueuedPulls reads a project's open, unretired queued PRs.
func openQueuedPulls(ctx context.Context, tx *sql.Tx, project string) (map[int64]queuedPull, error) {
	rows, err := tx.QueryContext(ctx, `SELECT v.number,v.state,v.base_ref,v.metadata_json FROM review_current_pulls p
JOIN review_pull_memberships m ON m.project_id=p.project_id AND m.number=p.number AND m.start_revision=p.start_revision
JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
WHERE p.project_id=? AND v.state='open'
AND NOT EXISTS(SELECT 1 FROM review_current_retired r WHERE r.project_id=p.project_id AND r.number=p.number)
ORDER BY p.number LIMIT 500`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]queuedPull{}
	for rows.Next() {
		var number int64
		var state, base, raw string
		if err = rows.Scan(&number, &state, &base, &raw); err != nil {
			return nil, err
		}
		q := queuedPull{base: base}
		if meta, err := reviews.ReadPullMetadata(raw, state); err == nil {
			q.branches = meta.Branches
		}
		out[number] = q
	}
	return out, rows.Err()
}

// frontOfQueue: the PR is open in the queue and nothing queued is in front
// of it. Its base is the delivery branch (main), or no other open queued PR's
// head branch is its base, so it heads its stack.
func frontOfQueue(queue map[int64]queuedPull, pull int64) bool {
	p, ok := queue[pull]
	if !ok || p.base == "" {
		return false
	}
	if p.branches != nil && p.base == p.branches.DeliveryRef {
		return true
	}
	for number, other := range queue {
		if number != pull && other.branches != nil && other.branches.HeadRef == p.base {
			return false
		}
	}
	return true
}
