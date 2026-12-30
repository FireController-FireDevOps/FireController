package reviewexec

import (
	"context"
	"database/sql"
	"sync"
)

// nextReviewSelection says whether automatic planning will actually pick a ready
// PR. Source eligibility alone is not selection: automatic scheduling can be
// off for the lane, or an earlier automatic selection can already have consumed
// this exact PR state. Both leave the PR ready but idle until a person
// requests a review or a digested fact changes. An empty result means another
// signal, such as a pending operation, already explains the lane.
func nextReviewSelection(ctx context.Context, tx *sql.Tx, project, channel string, pull int64) (string, error) {
	return reviewSelectionInSnapshot(ctx, tx, project, channel)(pull)
}

// The lane shares its schema and scheduling policy across ready PRs. Read
// them lazily so empty lanes and pending operations still need no basis.
func reviewSelectionInSnapshot(ctx context.Context, tx *sql.Tx, project, channel string) func(int64) (string, error) {
	scheduling := sync.OnceValues(func() (*schedulingRecord, error) {
		var hasScheduling, hasSelections bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='review_scheduling'),EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='review_automatic_selections')`).Scan(&hasScheduling, &hasSelections); err != nil {
			return nil, err
		}
		if !hasScheduling || !hasSelections {
			return nil, nil
		}
		s, err := readScheduling(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		return &s, nil
	})
	var revision int64
	var hasWorkspace, checked bool
	return func(pull int64) (string, error) {
		s, err := scheduling()
		if err != nil || s == nil {
			return "", err
		}
		if channel == "cli" && !s.AutomaticCLI || channel == "hosted" && !s.AutomaticHosted {
			return "manual", nil
		}
		pending, err := automaticHostedPendingPullChannel(ctx, tx, project, pull, channel)
		if err != nil || pending {
			return "", err
		}
		if !checked {
			revision, err = channelBasisRevision(ctx, tx, *s, channel)
			if err != nil {
				return "", err
			}
			hasWorkspace, err = automaticWorkspacePresent(ctx, tx)
			if err != nil {
				return "", err
			}
			checked = true
		}
		// Only a previous selection of this PR can have consumed its
		// current intent. Check the index before loading the digest facts.
		var prior bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_automatic_selections WHERE project_id=? AND pull_number=?)`, project, pull).Scan(&prior); err != nil {
			return "", err
		}
		if !prior {
			return "automatic", nil
		}
		basis, err := automaticPullBasisWithWorkspace(ctx, tx, project, pull, channel, revision, hasWorkspace)
		if err != nil {
			return "", err
		}
		var seen bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_automatic_selections WHERE project_id=? AND pull_number=? AND pull_basis_sha256=?)`, project, pull, basis).Scan(&seen); err != nil {
			return "", err
		}
		if seen {
			return "retained", nil
		}
		return "automatic", nil
	}
}
