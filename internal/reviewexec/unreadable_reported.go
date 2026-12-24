package reviewexec

import (
	"context"
	"strconv"
	"strings"
)

const unreadableSubject = "review_record_unreadable/"

// UnreadableReview is a PR with a saved review record that FireController has
// reported as unreadable. Pull 0 stands for the project's own records.
type UnreadableReview struct {
	ProjectID  string `json:"project_id"`
	PullNumber int64  `json:"pull_number"`
}

type reportedUnreadableKey struct{}

// WithReportedUnreadable lets the snapshot checks in this package pass over
// records of the PRs whose damage is already an open health issue in the same
// database, and returns those PRs. One damaged record would otherwise fail
// every backup of the installation. Damage nobody has reported still fails.
func WithReportedUnreadable(ctx context.Context, q EvidenceQuery) (context.Context, []UnreadableReview, error) {
	known, err := hasHealthIssues(ctx, q)
	if err != nil || !known {
		return ctx, nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT subject `+reportedUnreadableSQL+` ORDER BY subject`, len(unreadableSubject), unreadableSubject)
	if err != nil {
		return ctx, nil, err
	}
	defer rows.Close()
	reported := map[UnreadableReview]bool{}
	var list []UnreadableReview
	for rows.Next() {
		var subject string
		if err := rows.Scan(&subject); err != nil {
			return ctx, nil, err
		}
		project, number, ok := strings.Cut(strings.TrimPrefix(subject, unreadableSubject), "/")
		pull, err := strconv.ParseInt(number, 10, 64)
		if !ok || err != nil || !identifier.MatchString(project) || pull < 0 {
			continue
		}
		review := UnreadableReview{ProjectID: project, PullNumber: pull}
		if !reported[review] {
			reported[review] = true
			list = append(list, review)
		}
	}
	if err := rows.Err(); err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, reportedUnreadableKey{}, reported), list, nil
}

const reportedUnreadableSQL = `FROM instance_health_issues WHERE state='open' AND kind='controller_fault' AND substr(subject,1,?)=?`

// hasHealthIssues is false for a backup from before health issues.
func hasHealthIssues(ctx context.Context, q EvidenceQuery) (known bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='instance_health_issues')`).Scan(&known)
	return known, err
}

// OldestReportedUnreadable is when the oldest still open report of an
// unreadable review record was made, or "".
func OldestReportedUnreadable(ctx context.Context, q EvidenceQuery) (since string, err error) {
	known, err := hasHealthIssues(ctx, q)
	if err != nil || !known {
		return "", err
	}
	err = q.QueryRowContext(ctx, `SELECT COALESCE(min(first_seen_at),'') `+reportedUnreadableSQL, len(unreadableSubject), unreadableSubject).Scan(&since)
	return since, err
}

// PassReportedPull drops the refusal of a record that belongs to a reported PR.
func PassReportedPull(ctx context.Context, err error, project string, pull int64) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	reported, _ := ctx.Value(reportedUnreadableKey{}).(map[UnreadableReview]bool)
	if reported[UnreadableReview{ProjectID: project, PullNumber: pull}] {
		return nil
	}
	return err
}

// PassReportedOperation is PassReportedPull for a record known by its request.
func PassReportedOperation(ctx context.Context, q EvidenceQuery, err error, operation string) error {
	return passReported(ctx, q, err, `SELECT project_id,pull_number,state='cancelled' AND reason='`+unreadableWithdrawnReason+`' FROM review_operations WHERE id=?`, operation)
}

// PassReportedAttempt is PassReportedPull for a record known by its attempt.
func PassReportedAttempt(ctx context.Context, q EvidenceQuery, err error, attempt string) error {
	return passReported(ctx, q, err, `SELECT o.project_id,o.pull_number,o.state='cancelled' AND o.reason='`+unreadableWithdrawnReason+`' FROM review_execution_attempts a JOIN review_operations o ON o.id=a.operation_id WHERE a.id=?`, attempt)
}

func passReported(ctx context.Context, q EvidenceQuery, err error, query, id string) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	var project string
	var pull int64
	var withdrawn bool
	if q.QueryRowContext(ctx, query, id).Scan(&project, &pull, &withdrawn) != nil {
		return err
	}
	if withdrawn {
		return nil // Its damaged records are kept, but nothing uses them.
	}
	return PassReportedPull(ctx, err, project, pull)
}
