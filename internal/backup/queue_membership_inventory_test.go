package backup

import (
	"database/sql"
	"testing"
)

func TestQueueMembershipInventoryClosedReaderIsUnavailable(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	backupCode(t, validateQueueMembershipInventory(t.Context(), db), "backup_unavailable")
}
