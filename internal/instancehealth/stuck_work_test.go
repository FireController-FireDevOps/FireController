package instancehealth

import (
	"strings"
	"testing"
)

func TestStuckWorkRejectsFailedIssueScan(t *testing.T) {
	ctx := t.Context()
	store := phoneAlertStore(t)
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// SQLite reports the failure at Next, after the query opens.
	if _, err = tx.ExecContext(ctx, `CREATE TEMP VIEW instance_health_issues AS
    SELECT 'p' project_id, 'missing' subject, abs(-9223372036854775808) detail,
           'first' first_seen_at,0 reminders,'open' state,'review_blocked' kind,'' recipient`); err != nil {
		t.Fatal(err)
	}
	if got, err := readStuckWork(ctx, tx, "p"); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("got %+v, err %v", got, err)
	}
}
