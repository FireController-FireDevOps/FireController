package reviewexec

import (
	"database/sql"
	"slices"
	"testing"
)

func TestCLICaptureReleaseSelectionKeepsCurrentUnreadableSettlement(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Read-only ledger metadata. No capture files or release operations are used.
	rows, err := db.QueryContext(t.Context(), `
WITH review_execution_attempts(id,state,revision) AS (
	VALUES ('ordinary-completed','completed',2),('kept-unreadable','completed',2)
), review_execution_transitions(attempt_id,revision,reason,created_at) AS (
	VALUES ('ordinary-completed',2,'review_completed','2026-01-01T00:00:00Z'),
	       ('kept-unreadable',2,'cli_capture_unreadable','2026-01-01T00:00:00Z')
)
`+cliCaptureReleaseSelection, `["ordinary-completed","kept-unreadable"]`, "2026-01-02T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"ordinary-completed"}) {
		t.Fatalf("eligible release selection was %v, want only ordinary-completed", got)
	}
}
