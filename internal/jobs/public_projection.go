package jobs

import (
	"context"
	"database/sql"
)

type publicProjectionHook func(context.Context, *sql.Tx, string, []string) error

// Collect the changed jobs in their original effect order, so projection sees
// the final state of the entire dependency settlement in the same transaction.
func collectPublicProjection(config registration) (registration, func(context.Context, *sql.Tx, string) error) {
	refresh := config.publicProjection
	var changed []string
	if refresh != nil {
		seen := make(map[string]struct{})
		config.publicProjection = func(_ context.Context, _ *sql.Tx, _ string, jobs []string) error {
			for _, job := range jobs {
				if _, ok := seen[job]; !ok {
					seen[job] = struct{}{}
					changed = append(changed, job)
				}
			}
			return nil
		}
	}
	return config, func(ctx context.Context, tx *sql.Tx, project string) error {
		if len(changed) == 0 {
			return nil
		}
		return refresh(ctx, tx, project, changed)
	}
}
