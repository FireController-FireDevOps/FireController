package backup

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestManagedBackgroundWriteLoadStopProvenance(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := ReadStoreStatus(t.Context(), m.store)
	if err != nil || before.LastSuccess == nil {
		t.Fatal(before, err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	err = m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		cancel(backupphase.ErrCancelledByDeploy)
		_, err := loadManaged(ctx, tx)
		if managedStop(ctx, err) != backupphase.DeployStop {
			t.Fatal("real load did not observe stop", err)
		}
		return err
	})
	if managedStop(ctx, err) != backupphase.DeployStop {
		t.Fatal("background transaction lost observed deploy stop", err)
	}
	after, err := ReadStoreStatus(t.Context(), m.store)
	if err != nil || after.LastSuccess == nil || *after.LastSuccess != *before.LastSuccess {
		t.Fatal(after, err)
	}
	if !errors.Is(m.attempt(ctx), errDeployCancelled) {
		t.Fatal("cancelled attempt did not permit deploy retry")
	}
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal("fresh attempt could not retry", err)
	}
}
