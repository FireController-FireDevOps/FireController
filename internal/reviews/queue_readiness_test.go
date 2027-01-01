package reviews

import (
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestDeliveryQueueReadinessRequiresRetainedLinks(t *testing.T) {
	ctx := t.Context()
	f := newAPIFixture(t)
	if err := EnsureSchema(ctx, f.store); err != nil {
		t.Fatal("fresh workspace", err)
	}
	f.observe(t, reviewRequest(0, []PullInput{samplePull(1, "Retained pull")}), "readiness-original")
	f.observe(t, reviewRequest(1, []PullInput{samplePull(1, "Current pull")}), "readiness-current")
	if err := ValidateDeliveryQueueReadiness(ctx, f.store.DB()); err != nil {
		t.Fatal("current linked workspace", err)
	}
	// Isolate the older observation, not the workspace head, to assert that
	// current readiness also requires exact retained Delivery history.
	if _, err := f.store.DB().ExecContext(ctx, `DELETE FROM review_queue_snapshots
 WHERE project_id=? AND snapshot_id=(SELECT snapshot_id FROM review_snapshots
 WHERE project_id=? AND revision=1)`, f.project, f.project); err != nil {
		t.Fatal(err)
	}
	err := ValidateDeliveryQueueReadiness(ctx, f.store.DB())
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Code != "schema_unsupported" {
		t.Fatalf("unlinked history must refuse current startup, got %v", err)
	}
	var snapshots, links int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM review_snapshots WHERE project_id=?),
 (SELECT count(*) FROM review_queue_snapshots WHERE project_id=?)`, f.project, f.project).Scan(&snapshots, &links); err != nil || snapshots != 2 || links != 1 {
		t.Fatalf("readiness refusal changed retained state, snapshots=%d links=%d err=%v", snapshots, links, err)
	}
}
