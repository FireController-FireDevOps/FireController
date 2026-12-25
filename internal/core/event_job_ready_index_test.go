package core_test

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestJobReadyIndexInstallsOnFreshAndPredecessor(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "store")
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	instance := store.InstanceID()
	if err := core.ValidateEventJobReadyIndex(ctx, store.DB(), true); err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().ExecContext(ctx, `DROP INDEX events_job_ready_resource_sequence;
 DELETE FROM metadata WHERE key='schema:event_job_ready_index'`)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if store.InstanceID() != instance {
		t.Fatal("startup changed store identity")
	}
	if err := core.ValidateEventJobReadyIndex(ctx, store.DB(), true); err != nil {
		t.Fatal(err)
	}
	var stamp string
	if err := store.DB().QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='schema:event_job_ready_index'`).Scan(&stamp); err != nil || stamp != "1" {
		t.Fatalf("index owner stamp = %q, %v", stamp, err)
	}
}
