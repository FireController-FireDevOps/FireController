package backup

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestQueueMembershipUnstampedInlineConfiguration(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `CREATE TABLE review_execution_config(body_json TEXT NOT NULL);
 INSERT INTO review_execution_config VALUES('{"queue":[2]}');`); err != nil {
		t.Fatal(err)
	}
	if err := validateQueueMembershipInventory(t.Context(), db, false, true); err != nil {
		t.Fatalf("inline configuration without a membership schema was refused: %v", err)
	}
}

func TestQueueMembershipUnstampedCurrentReviewArchiveRefused(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	// An inline configuration is not sufficient to make a current Review
	// snapshot valid without its authoritative queue link.
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE review_execution_config
 SET body_json=json_set(body_json,'$.queue',json((SELECT queue_json FROM review_queue_versions v
 WHERE v.project_id=review_execution_config.project_id AND v.id=json_extract(body_json,'$.queue'))))
 WHERE json_type(body_json,'$.queue')='text';
 DROP TABLE review_queue_snapshots;
 DROP TABLE review_queue_versions;
 DELETE FROM metadata WHERE key=?;`, "schema:"+reviews.QueueMembershipDomain); err != nil {
		t.Fatal(err)
	}
	if err := validateQueueMembershipInventory(ctx, f.store.DB(), false, true); err != nil {
		t.Fatalf("inline configuration was not the invalid part of the archive: %v", err)
	}
	_, err := Create(ctx, f.store, f.dir, filepath.Join(t.TempDir(), "bundles"))
	backupCode(t, err, "backup_invalid")
}

func TestQueueMembershipInventoryClosedReaderIsUnavailable(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, stamped := range []bool{false, true} {
		err := validateQueueMembershipInventory(t.Context(), db, stamped, true)
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "backup_unavailable" {
			t.Fatalf("stamped=%v: unexpected operational error %v", stamped, err)
		}
	}
}
