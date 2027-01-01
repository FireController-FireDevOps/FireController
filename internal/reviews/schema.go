package reviews

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// EnsureSchema checks the reviews read-model domains during startup.
// Request handlers never perform DDL.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	if err := EnsureQueueMembershipSchema(ctx, store); err != nil {
		return err
	}
	for _, domain := range []string{"reviews", ActivityIndexDomain, RunOrderBasisDomain, CurrentNonworkerFrontDomain, "review_retention_indexes", "review_hosted_request_times", QueueWindowCacheDomain, ExternalHostedIdentityDomain} {
		if err := store.EnsureSchema(ctx, domain); err != nil {
			return err
		}
	}
	return EnsureNotificationSchema(ctx, store)
}

// ValidateDeliveryQueueReadiness is a current-serving fence, not historical
// inventory admission. A fresh workspace needs no links; retained snapshots
// cannot become readable just by installing empty queue membership tables.
func ValidateDeliveryQueueReadiness(ctx context.Context, q HistoryQuery) error {
	var hasSnapshots bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_snapshots)`).Scan(&hasSnapshots); err != nil || !hasSnapshots {
		return err
	}
	unsupported := func() error {
		return core.Fail("schema_unsupported", "Retained review snapshots require verified Delivery queue membership before serving.", 409)
	}
	var missing bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_snapshots s WHERE NOT EXISTS(
 SELECT 1 FROM review_queue_snapshots qs JOIN review_queue_versions qv
 ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 WHERE (qs.project_id,qs.snapshot_id)=(s.project_id,s.snapshot_id)))`).Scan(&missing)
	if err == nil && missing {
		return unsupported()
	}
	return err
}
