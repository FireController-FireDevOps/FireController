package instancehealth

import (
	"context"
	"database/sql"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

// StuckWork is an optional read-only projection. Its links never replace or
// remove the original independent operator issues.
type StuckWork struct {
	ProjectID       string   `json:"project_id"`
	ProjectName     string   `json:"project_name"`
	PullNumber      int64    `json:"pull_number"`
	Kind            string   `json:"kind"`
	Detail          string   `json:"detail"`
	Since           string   `json:"since"`
	Reminders       int      `json:"reminders"`
	Channel         string   `json:"channel"`
	OperationID     string   `json:"operation_id"`
	IssueID         string   `json:"issue_id"`
	RelatedIssueIDs []string `json:"related_issue_ids,omitempty"`
}

type stuckFaultKey struct{ project, reference string }

func exactReviewFaultReference(ref string) bool {
	return len(ref) == len("review_operation_")+32 && strings.HasPrefix(ref, "review_operation_") || len(ref) == len("review_attempt_")+32 && strings.HasPrefix(ref, "review_attempt_")
}

func typedStuckFault(issue Issue, retainedIdentity string) (stuckFaultKey, bool) {
	if issue.Kind != "controller_fault" || issue.State != "open" || retainedIdentity == "" {
		return stuckFaultKey{}, false
	}
	parts := strings.Split(issue.Subject, "/")
	if len(parts) != 3 ||
		len(parts[0]) != len("project_")+32 || !strings.HasPrefix(parts[0], "project_") || !referencePattern.MatchString(parts[0]) ||
		len(parts[1]) != len("worker_")+32 || !strings.HasPrefix(parts[1], "worker_") || !referencePattern.MatchString(parts[1]) ||
		!referencePattern.MatchString(parts[2]) ||
		!exactReviewFaultReference(parts[2]) {
		return stuckFaultKey{}, false
	}
	_, expected := healthidentity.Report(parts[0], parts[1], issue.Kind, parts[2])
	if retainedIdentity != expected {
		return stuckFaultKey{}, false
	}
	return stuckFaultKey{parts[0], parts[2]}, true
}

const stuckReviewOperationsSQL = `SELECT i.id,i.detail,i.first_seen_at,i.reminders,
 p.id,p.name,o.pull_number,o.channel,o.id,COALESCE(a.id,'')
 FROM instance_health_issues i
 JOIN review_operations o ON o.id=i.subject
 JOIN projects p ON p.id=o.project_id
 LEFT JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.project_id=o.project_id AND a.operation_id=o.id
 WHERE i.kind='stuck_review_operation' AND i.state='open' AND i.recipient='' AND i.report_identity=''
 AND o.state IN ('preparing','posting','active','uncertain')
 AND o.pull_number>0 AND o.channel IN ('cli','hosted')
 AND NOT EXISTS(SELECT 1 FROM project_archives archived WHERE archived.project_id=p.id)
 ORDER BY i.first_seen_at,i.id LIMIT 50`

// Only issues from the existing bounded authorized page are considered for
// grouping. An operation's current attempt must independently match all keys
// from the same read transaction. Missing links leave the report independent.
func readStuckReviewOperations(ctx context.Context, tx *sql.Tx, issues []Issue) ([]StuckWork, error) {
	faults := map[stuckFaultKey][]string{}
	for _, issue := range issues {
		if issue.Kind != "controller_fault" || issue.State != "open" {
			continue
		}
		var identity string
		if err := tx.QueryRowContext(ctx, "SELECT report_identity FROM instance_health_issues WHERE id=?", issue.ID).Scan(&identity); err != nil {
			return nil, err
		}
		if key, ok := typedStuckFault(issue, identity); ok {
			faults[key] = append(faults[key], issue.ID)
		}
	}
	rows, err := tx.QueryContext(ctx, stuckReviewOperationsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StuckWork{}
	for rows.Next() {
		w := StuckWork{Kind: "stuck_review_operation"}
		var attemptID string
		if err = rows.Scan(&w.IssueID, &w.Detail, &w.Since, &w.Reminders, &w.ProjectID, &w.ProjectName, &w.PullNumber, &w.Channel, &w.OperationID, &attemptID); err != nil {
			return nil, err
		}
		w.RelatedIssueIDs = append(w.RelatedIssueIDs, faults[stuckFaultKey{w.ProjectID, w.OperationID}]...)
		if attemptID != "" {
			w.RelatedIssueIDs = append(w.RelatedIssueIDs, faults[stuckFaultKey{w.ProjectID, attemptID}]...)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
