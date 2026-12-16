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
	"strings"
)

type branchOpening struct {
	project string
	worker  string
}

func branchOpeningKey(subject string) string {
	return "instance_health:branch_contact_opening:" + subject
}

const (
	maxBranchOpeningContacts = 256
	maxBranchOpeningBytes    = 65536
)

type branchContactOpening struct {
	Issue   string   `json:"issue"`
	Project string   `json:"project"`
	Workers []string `json:"workers"`
}

func readBranchContactOpening(ctx context.Context, tx *sql.Tx, subject string) (branchContactOpening, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(value AS BLOB))<=? THEN value ELSE '' END FROM metadata WHERE key=?`, maxBranchOpeningBytes, branchOpeningKey(subject)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return branchContactOpening{}, nil
	}
	if err != nil {
		return branchContactOpening{}, err
	}
	var receipt branchContactOpening
	if json.Unmarshal([]byte(raw), &receipt) == nil && len(receipt.Workers) <= maxBranchOpeningContacts {
		return receipt, nil
	}
	// Preserve the original one-recipient metadata format through upgrades.
	if parts := strings.Split(raw, " "); len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "" {
		return branchContactOpening{Issue: parts[0], Project: parts[1], Workers: []string{parts[2]}}, nil
	}
	return branchContactOpening{}, nil
}

// Bind each successful branch contact opening to the exact committed issue,
// project and worker. A later roster can skip only previously covered recipients.
func recordBranchOpenings(ctx context.Context, tx *sql.Tx, openings map[string]branchOpening) error {
	for subject, opening := range openings {
		var issue string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM instance_health_issues
 WHERE kind=? AND subject=? AND report_identity='' AND state='open'`, branchCIKind, subject).Scan(&issue); err != nil {
			return err
		}
		receipt, err := readBranchContactOpening(ctx, tx, subject)
		if err != nil {
			return err
		}
		if receipt.Issue != issue || receipt.Project != opening.project {
			receipt = branchContactOpening{Issue: issue, Project: opening.project}
		}
		if slices.Contains(receipt.Workers, opening.worker) || len(receipt.Workers) >= maxBranchOpeningContacts {
			continue
		}
		receipt.Workers = append(receipt.Workers, opening.worker)
		raw, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		// Preserve known receipts at the cap rather than replace them with an unreadable record.
		if len(raw) > maxBranchOpeningBytes {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, branchOpeningKey(subject), string(raw)); err != nil {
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
	FailureSet     string   `json:"failure_set,omitempty"`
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

var errBranchOpeningCoverage = errors.New("same-project branch opening coverage is unavailable")

func canRetainBranchOperatorCoverage(row branchOperatorOpening, issue Issue, project string) bool {
	return row.Issue == issue.ID && row.Project == project && row.Transition != ""
}

func retireSupersededBranchOpening(ctx context.Context, tx *sql.Tx, subject string, observed branchOperatorOpening) error {
	previous, err := readBranchOperatorOpening(ctx, tx, subject)
	if err != nil {
		return err
	}
	if previous.Transition == observed.Transition ||
		(previous.FailureSet != "" && previous.FailureSet == observed.FailureSet) {
		return nil
	}
	// The issue can still be reconciled, but an old-set opening must never
	// cover its replacement. A later poll recreates the exact receipts.
	_, err = tx.ExecContext(ctx, `DELETE FROM metadata WHERE key IN (?,?)`,
		branchOpeningKey(subject), branchOperatorOpeningKey(subject))
	return err
}

func recordBranchOperatorDelivery(ctx context.Context, tx *sql.Tx, issue Issue, project, worker string) error {
	row, err := readBranchOperatorOpening(ctx, tx, issue.Subject)
	if err != nil {
		return err
	}
	origin, _, _ := strings.Cut(issue.Subject, " ")
	if origin != project {
		return nil
	}
	if !canRetainBranchOperatorCoverage(row, issue, project) {
		return errBranchOpeningCoverage
	}
	if slices.Contains(row.Delivered, worker) {
		return nil
	}
	if len(row.Delivered) >= 16 {
		return errBranchOpeningCoverage
	}
	row.Delivered = append(row.Delivered, worker)
	return writeBranchOperatorOpening(ctx, tx, issue.Subject, row)
}
