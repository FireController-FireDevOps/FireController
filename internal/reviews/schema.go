package reviews

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// EnsureSchema checks the reviews read-model schema during startup.
// Request handlers never perform DDL.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	if err := store.EnsureSchema(ctx, "reviews", core.ReviewPullTextsStep, []string{
		"ALTER TABLE review_finding_versions ADD COLUMN corrected_severity TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE review_finding_versions ADD COLUMN severity_reason TEXT NOT NULL DEFAULT ''",
		"DROP VIEW review_findings", core.ReviewFindingsViewSQL,
	}); err != nil {
		return err
	}
	if err := store.EnsureSchema(ctx, ActivityIndexDomain); err != nil {
		return err
	}
	if err := store.EnsureSchema(ctx, "review_retention_indexes"); err != nil {
		return err
	}
	if err := store.EnsureSchema(ctx, "review_hosted_request_times"); err != nil {
		return err
	}
	return EnsureNotificationSchema(ctx, store)
}
