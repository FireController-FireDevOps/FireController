package reviewexec

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestLifecycleQueueCloseOnlyWithdrawsUndispatchedPriorRequests(t *testing.T) {
	f := supervisorFixture(t)
	f.configure(t, otherAttemptProject, "other-account", 0, false)
	started := f.enqueue(t, attemptProject, "lifecycle-started", "hosted", 2, 1)
	attempt := f.start(t, attemptProject, started)
	queued := f.enqueue(t, attemptProject, "lifecycle-queued", "cli", 2, 1)
	other := f.enqueue(t, otherAttemptProject, "lifecycle-other-project", "cli", 2, 1)
	// Put the read boundary comfortably beyond the prior timestamp and make
	// the already-created fixture's newer request clearly outside that read.
	observedAt := time.Now().Add(time.Second).UTC()
	retire := func() []string {
		t.Helper()
		var ids []string
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			ids, err = f.e.retireLifecycleQueued(ctx, tx, attemptProject, 2, "closed", "", observedAt.Format(time.RFC3339Nano))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := retire(); len(ids) != 1 || ids[0] != queued.ID {
		t.Fatalf("retired the wrong requests: %v", ids)
	}
	late := f.enqueue(t, attemptProject, "lifecycle-newer", "cli", 2, 1)
	if _, err := f.store.DB().Exec(`UPDATE review_operations SET created_at=?,updated_at=? WHERE id=?`,
		observedAt.Add(time.Second).Format(time.RFC3339Nano), observedAt.Add(time.Second).Format(time.RFC3339Nano), late.ID); err != nil {
		t.Fatal(err)
	}
	if ids := retire(); len(ids) != 0 {
		t.Fatalf("repeated close withdrew another request: %v", ids)
	}
	for _, want := range []struct{ id, project, token, state, reason, attempt string }{
		{queued.ID, attemptProject, f.writer, "cancelled", "target_closed", ""},
		{started.ID, attemptProject, f.writer, "preparing", "", attempt.ID},
		{late.ID, attemptProject, f.writer, "queued", "", ""},
		{other.ID, otherAttemptProject, f.other, "queued", "", ""},
	} {
		got, err := f.e.ReadOperation(t.Context(), f.scope(t, want.project, want.token, false), want.id)
		if err != nil || got.State != want.state || got.Reason != want.reason || got.AttemptID != want.attempt {
			t.Fatalf("operation did not keep its expected state: %+v, %v", got, err)
		}
	}
}
