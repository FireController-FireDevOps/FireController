package reviewexec

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// EnsureEvidenceSchema installs the private immutable capture ledger at startup.
func EnsureEvidenceSchema(ctx context.Context, store *core.Store) error {
	if err := store.EnsureSchema(ctx, "review_evidence"); err != nil {
		return err
	}
	return store.EnsureSchema(ctx, "review_hosted_submission_evidence")
}
