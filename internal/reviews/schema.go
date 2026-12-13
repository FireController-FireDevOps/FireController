package reviews

import (
	"context"
	"database/sql"
	"strings"

	"github.com/benhook1013/FireController/internal/core"
)

// EnsureSchema creates the fixed reviews read-model schema during startup.
// Request handlers never perform DDL or compatibility migrations.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	if err := EnsureQueueMembershipSchema(ctx, store); err != nil {
		return err
	}
	if err := store.EnsureCurrentSchema(ctx, "reviews", ReviewTopologySchemaVersion, reviewsCurrentSchema,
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
		ValidateDeliverySnapshotLinks, ValidateHistoryReferences, ValidateReviewSizeCompletion, ValidateReviewTopologyHistory,
	} {
		if err := validate(ctx, conn); err != nil {
			return err
		}
	}
	return nil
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
