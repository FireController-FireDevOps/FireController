package instancehealth

import (
	"context"
	"database/sql"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// ReconcileCIReadFaults saves one check's CI read faults, which production
// reads from the process-wide tracker.
func ReconcileCIReadFaults(ctx context.Context, store *core.Store, now time.Time, faults ...reviewprovider.CIReadFault) error {
	return store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return reconcile(ctx, tx, now, []finding{ciReadFailures(now, func(time.Time) ([]reviewprovider.CIReadFault, bool) { return faults, true })})
	})
}
