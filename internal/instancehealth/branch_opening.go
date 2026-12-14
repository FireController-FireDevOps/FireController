package instancehealth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
 ON CONFLICT(key) DO UPDATE SET value=excluded.value
 WHERE substr(metadata.value,1,length(?))<>?`,
			branchOpeningKey(subject), branchOpeningValue(issue, opening.project, opening.worker), issue+" ", issue+" "); err != nil {
			return err
		}
	}
	return nil
}

// One bounded row per subject holds the original transition for an open issue
// and the same-project operator recipients whose opening actually committed.
type branchOperatorOpening struct {
	Issue          string   `json:"issue"`
	Project        string   `json:"project"`
	Transition     string   `json:"transition"`
	Delivered      []string `json:"delivered,omitempty"`
	ContactCursor  string   `json:"contact_cursor,omitempty"`
	contactSubject string
}

func branchContactCursorKey(subject string) string {
	return "instance_health:branch_contact_notice:" + subject
}

func branchContactCursor(ctx context.Context, tx *sql.Tx, subject string) (string, error) {
	var cursor string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(value)<=19 THEN value ELSE '' END FROM metadata WHERE key=?`,
		branchContactCursorKey(subject)).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "0", nil
	}
	if err != nil {
		return "", err
	}
	n, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != cursor {
		return "", nil
	}
	return cursor, nil
}

func branchOperatorOpeningKey(subject string) string {
	return "instance_health:branch_operator_opening:" + subject
}

func branchFailureTransition(state branchState, head string) string {
	ids := state.FailedIDs
	if len(ids) == 0 {
		ids = state.Failed
	}
	raw, _ := json.Marshal([]any{state.RepositoryID, head, ids})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func readBranchOperatorOpening(ctx context.Context, tx *sql.Tx, subject string) (branchOperatorOpening, error) {
	var row branchOperatorOpening
	var value string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(value)<=65536 THEN value ELSE '' END FROM metadata WHERE key=?`,
		branchOperatorOpeningKey(subject)).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil
	}
	if err != nil {
		return row, err
	}
	// An unreadable receipt never authorizes suppression.
	if json.Unmarshal([]byte(value), &row) != nil || len(row.Delivered) > 16 {
		return branchOperatorOpening{}, nil
	}
	return row, nil
}

func writeBranchOperatorOpening(ctx context.Context, tx *sql.Tx, subject string, row branchOperatorOpening) error {
	value, err := json.Marshal(row)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, branchOperatorOpeningKey(subject), string(value))
	return err
}

func recordBranchOperatorDelivery(ctx context.Context, tx *sql.Tx, issue Issue, project, worker string) error {
	row, err := readBranchOperatorOpening(ctx, tx, issue.Subject)
	if err != nil || row.Issue != issue.ID || row.Project != project || slices.Contains(row.Delivered, worker) || len(row.Delivered) >= 16 {
		return err
	}
	row.Delivered = append(row.Delivered, worker)
	return writeBranchOperatorOpening(ctx, tx, issue.Subject, row)
}
