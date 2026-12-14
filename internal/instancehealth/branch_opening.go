package instancehealth

import (
	"context"
	"database/sql"
)

type branchOpening struct {
	project string
	worker  string
}

func branchOpeningKey(subject string) string {
	return "instance_health:branch_contact_opening:" + subject
}
func branchOpeningValue(issue, project, worker string) string {
	return issue + " " + project + " " + worker
}

// Bind a successful branch contact opening to the exact committed issue and
// worker. The later operator pass may read a different roster. It skips only
// this delivered recipient, not the opening for any other operator.
func recordBranchOpenings(ctx context.Context, tx *sql.Tx, openings map[string]branchOpening) error {
	for subject, opening := range openings {
		var issue string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM instance_health_issues
 WHERE kind=? AND subject=? AND report_identity='' AND state='open'`,
			branchCIKind, subject).Scan(&issue); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
			branchOpeningKey(subject), branchOpeningValue(issue, opening.project, opening.worker)); err != nil {
			return err
		}
	}
	return nil
}
