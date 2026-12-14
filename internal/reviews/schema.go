package reviews

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/benhook1013/FireController/internal/core"
)

// EnsureSchema creates the fixed reviews read-model schema during startup.
// Request handlers never perform DDL or compatibility migrations.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	if err := EnsureQueueMembershipSchema(ctx, store); err != nil {
		return err
	}
	if err := store.EnsureCurrentSchema(ctx, "reviews", ReviewRetirementOwnershipSchemaVersion, reviewsCurrentSchema,
		sameDDL, validateCurrentReviews); err != nil {
		return err
	}
	if err := store.EnsureCurrentSchema(ctx, ActivityIndexDomain, 1, activityCurrentSchema(), sameDDL,
		func(ctx context.Context, conn *sql.Conn) error { return ValidateActivityIndex(ctx, conn) }); err != nil {
		return err
	}
	if err := store.EnsureCurrentSchema(ctx, RunOrderBasisDomain, 1, runOrderCurrentSchema(), sameDDL,
		func(ctx context.Context, conn *sql.Conn) error { return ValidateRunOrderBasis(ctx, conn) }); err != nil {
		return err
	}
	if err := store.EnsureSchemaWithCompatibility(ctx, CurrentNonworkerFrontDomain, [][]string{CurrentNonworkerFrontSchemaSQL()},
		checkCurrentNonworkerFront, nil); err != nil {
		return err
	}
	if err := store.EnsureSchema(ctx, "review_retention_indexes", SnapshotReferenceIndexSchemaSQL()); err != nil {
		return err
	}
	if err := store.EnsureSchema(ctx, "review_hosted_request_times", HostedRequestTimeSchemaSQL()); err != nil {
		return err
	}
	if err := ensureQueueWindowCacheSchema(ctx, store); err != nil {
		return err
	}
	if err := ensureExternalHostedIdentitySchema(ctx, store); err != nil {
		return err
	}
	return EnsureNotificationSchema(ctx, store)
}

func validateCurrentReviews(ctx context.Context, conn *sql.Conn) error {
	// These two witness layouts own all objects attached to their tables.
	// Keep startup's closed inventory consistent with backup inspection.
	for _, layout := range []func(context.Context, HistoryQuery, bool) error{
		ReviewSizeCompletionLayout, ReviewTopologyLayout,
	} {
		if err := layout(ctx, conn, true); err != nil {
			return err
		}
	}
	for _, validate := range []func(context.Context, HistoryQuery) error{
		ValidateDeliveryQueueReadiness, ValidateHistoryReferences, ValidateReviewSizeCompletion, ValidateReviewTopologyHistory,
	} {
		if err := validate(ctx, conn); err != nil {
			return err
		}
	}
	return nil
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
	var version string
	err := q.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, "schema:"+QueueMembershipDomain).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || err == nil && version != "2" {
		return unsupported()
	}
	if err != nil {
		return err
	}
	if err := ValidateQueueMembershipSchema(ctx, q); err != nil {
		return err
	}
	var missing bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_snapshots s WHERE NOT EXISTS(
 SELECT 1 FROM review_queue_snapshots qs JOIN review_queue_versions qv
 ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 WHERE (qs.project_id,qs.snapshot_id)=(s.project_id,s.snapshot_id)))`).Scan(&missing)
	if err == nil && missing {
		return unsupported()
	}
	return err
}

func reviewSchemaDefinition(body string) string {
	return strings.TrimSuffix(strings.TrimSpace(body), ";")
}

// SnapshotReferenceIndexSchemaSQL returns the canonical retention index DDL
// for startup and backup validation. Both key columns let retention and
// SQLite check a snapshot reference without scanning project history.
// The workspace has at most one row per project and already uses its primary key.
func SnapshotReferenceIndexSchemaSQL() []string {
	return []string{
		`CREATE INDEX review_pull_versions_snapshot ON review_pull_versions(project_id,version_revision)`,
		`CREATE INDEX review_run_versions_snapshot ON review_run_versions(project_id,version_revision)`,
		`CREATE INDEX review_attempt_versions_snapshot ON review_attempt_versions(project_id,version_revision)`,
		`CREATE INDEX review_retired_versions_snapshot ON review_retired_versions(project_id,version_revision)`,
		`CREATE INDEX review_pull_memberships_snapshot_start ON review_pull_memberships(project_id,start_revision)`,
		`CREATE INDEX review_run_memberships_snapshot_start ON review_run_memberships(project_id,start_revision)`,
		`CREATE INDEX review_attempt_memberships_snapshot_start ON review_attempt_memberships(project_id,start_revision)`,
		`CREATE INDEX review_retired_memberships_snapshot_start ON review_retired_memberships(project_id,start_revision)`,
		`CREATE INDEX review_pull_memberships_snapshot_end ON review_pull_memberships(project_id,end_revision)`,
		`CREATE INDEX review_run_memberships_snapshot_end ON review_run_memberships(project_id,end_revision)`,
		`CREATE INDEX review_attempt_memberships_snapshot_end ON review_attempt_memberships(project_id,end_revision)`,
		`CREATE INDEX review_retired_memberships_snapshot_end ON review_retired_memberships(project_id,end_revision)`,
	}
}
