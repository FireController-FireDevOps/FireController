package reviewexec

import (
	"context"
	"database/sql"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/adoptionholds"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Carried obligations restrict execution without supplying native evidence or
// changing comparison coverage. Imported bodies never enter compact outcomes.
func requireSourceObligationsClear(ctx context.Context, tx *sql.Tx, project string, pull int64) error {
	pending, err := adoptionholds.HasOpen(ctx, tx, project, pull)
	return requireNoSourceObligations(pending, err)
}

// requireNoSourceObligations decides whether a review may start. Obligations
// that cannot be read hold only the merge (unreadable_findings.go).
func requireNoSourceObligations(pending bool, err error) error {
	if err != nil {
		if err = sourceObligationReadError(err); storedRecordRefused(err) {
			return nil
		}
		return err
	}
	if pending {
		return sourceHold("source_obligations_pending")
	}
	return nil
}

func sourceObligationCount(ctx context.Context, tx *sql.Tx, project string, pull int64) (int64, error) {
	facts, err := adoptionholds.ReadFacts(ctx, tx, project, pull)
	if err != nil {
		found, err := checkedFindings(ctx, tx, project, pull, sourceObligationReadError(err))
		return found.obligations, err
	}
	return facts.Open - facts.Unassigned, nil
}

func sourceObligationReadError(err error) error {
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code == "repository_changed" {
		return sourceHold("repository_changed")
	}
	if adoptionholds.IsProjectStateError(err) {
		return &automaticProjectStateError{err}
	}
	return err
}

func unassignedCarriedRouteCount(ctx context.Context, tx *sql.Tx, project string, pull int64) (int64, error) {
	facts, err := adoptionholds.ReadFacts(ctx, tx, project, pull)
	if err != nil {
		found, err := checkedFindings(ctx, tx, project, pull, sourceObligationReadError(err))
		return found.unassigned, err
	}
	return facts.Unassigned, nil
}
