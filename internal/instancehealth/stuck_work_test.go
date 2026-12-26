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
	// Return one row before SQLite encounters the overflow. A first-row
	// failure can surface at QueryContext instead of iteration.
	for _, q := range []string{
		`CREATE TEMP TABLE issues(first_seen_at INTEGER PRIMARY KEY, value INTEGER)`,
		`INSERT INTO issues VALUES(1,1),(2,-9223372036854775808)`,
		`CREATE TEMP VIEW instance_health_issues AS
         SELECT 'p' project_id, 'missing' subject, abs(value) detail,
                first_seen_at,0 reminders,'open' state,'review_blocked' kind,'' recipient FROM issues`,
	} {
		if _, err = tx.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := readStuckWork(ctx, tx, "p"); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("got %+v, err %v", got, err)
	}
}
