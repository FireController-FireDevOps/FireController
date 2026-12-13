package backup

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/reviews"
)

func TestQueueMembershipUnstampedInlineArchive(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	// Reconstruct the supported predecessor shape from its ordinary queue.
	// Older configurations stored the exact array inline and had no queue
	// membership domain; inspection and inactive copy must not migrate it.
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE review_execution_config
 SET body_json=json_set(body_json,'$.queue',json((SELECT queue_json FROM review_queue_versions v
 WHERE v.project_id=review_execution_config.project_id AND v.id=json_extract(body_json,'$.queue'))))
 WHERE json_type(body_json,'$.queue')='text';
 DROP TABLE review_queue_snapshots;
 DROP TABLE review_queue_versions;
 DELETE FROM metadata WHERE key=?;`, "schema:"+reviews.QueueMembershipDomain); err != nil {
		t.Fatal(err)
	}
	bundle := restoreBundle(t, f)
	if _, err := Inspect(ctx, bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	if restored, err := Restore(ctx, bundle.Path, destination); err != nil || restored.State != "inactive" {
		t.Fatal(restored, err)
	}
	copyDB, err := openSnapshot(ctx, filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var queue string
	var stamped bool
	if err := copyDB.QueryRowContext(ctx, `SELECT json_extract(body_json,'$.queue'),
 EXISTS(SELECT 1 FROM metadata WHERE key=?) FROM review_execution_config WHERE project_id=?`,
		"schema:"+reviews.QueueMembershipDomain, f.project).Scan(&queue, &stamped); err != nil || queue != "[2]" || stamped {
		t.Fatalf("retained queue %q, stamped=%v, err=%v", queue, stamped, err)
	}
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
