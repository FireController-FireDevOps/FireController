package reviewexec

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type changedLinesProvider interface {
	ChangedLines(ctx context.Context, repository, from, to string) (int64, error)
}

// ChangedLines counts the lines changed between two commits in a project's
// repository, read with the project's own GitHub credential.
func (e *Engine) ChangedLines(ctx context.Context, project, from, to string) (int64, error) {
	var repository, capability string
	var held bool
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		c, _, err := readConfiguration(ctx, tx, project)
		if err != nil {
			return err
		}
		capability = c.CapabilityID
		return tx.QueryRowContext(ctx, `SELECT repository,EXISTS(SELECT 1 FROM metadata
			WHERE (key='restore:provider_state' AND value='held') OR (key='restore:state' AND value='inactive')) FROM projects WHERE id=?`, project).Scan(&repository, &held)
	})
	if err != nil {
		return 0, err
	}
	provider, ok := e.pullMergeProviders[capability].(changedLinesProvider)
	if held || !ok {
		return 0, core.Fail("github_unavailable", "This project has no GitHub connection to compare commits with.", http.StatusConflict)
	}
	return provider.ChangedLines(ctx, repository, from, to)
}
