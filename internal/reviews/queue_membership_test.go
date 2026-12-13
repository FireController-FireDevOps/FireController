package reviews

import "testing"

func TestRetainQueueMembershipExactDuplicateIsIdempotent(t *testing.T) {
	f := newAPIFixture(t)
	ctx, db := t.Context(), f.store.DB()
	first, err := RetainQueueMembership(ctx, db, f.project, []int64{2, 4})
	if err != nil {
		t.Fatal(err)
	}
	second, err := RetainQueueMembership(ctx, db, f.project, []int64{2, 4})
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("duplicate membership got version %q, want %q", second, first)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM review_queue_versions
 WHERE project_id=? AND id=? AND queue_json=?`, f.project, first, "[2,4]").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("retained membership rows = %d, want 1", count)
	}
}
