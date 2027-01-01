package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (a *api) followProjectRepository(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct {
		Repository string `json:"repository"`
	}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if !validRepository(request.Repository) {
		core.WriteError(w, core.Fail("validation_failed", "repository must be OWNER/NAME.", 400))
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	mutation := core.Mutation{Operation: "projects.repository", Target: scope.ProjectID, Key: k, Request: request}
	if receipt, found, err := a.store.Replay(r.Context(), scope, mutation); err != nil || found {
		complete(w, receipt, err)
		return
	}
	var expected string
	if err = a.store.ReadForWrite(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT repository FROM projects WHERE id=?`, scope.ProjectID).Scan(&expected)
	}); err != nil {
		core.WriteError(w, err)
		return
	}
	if a.resolver == nil {
		core.WriteError(w, core.Fail("provider_unavailable", "Repository verification is not configured.", 503))
		return
	}
	// Network identity verification is explicit and never occupies a transaction.
	identity, err := a.resolver(r.Context(), request.Repository)
	if err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "repository_not_found" && failure.Status == http.StatusNotFound {
			core.WriteError(w, core.Fail("repository_not_found", "The requested GitHub repository was not found.", http.StatusNotFound))
			return
		}
		core.WriteError(w, core.Fail("provider_unavailable", "GitHub repository identity could not be verified.", 503))
		return
	}
	if identity.ID <= 0 || !validRepository(identity.FullName) {
		core.WriteError(w, core.Fail("provider_unavailable", "GitHub repository identity could not be verified.", 503))
		return
	}
	result, err := a.store.Mutate(r.Context(), scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		var id int64
		var previous string
		if err := tx.QueryRowContext(ctx, `SELECT github_repository_id,repository FROM projects WHERE id=?`, scope.ProjectID).Scan(&id, &previous); err != nil {
			return nil, err
		}
		if id != identity.ID {
			return nil, core.Fail("repository_identity_mismatch", "That repository is a different GitHub repository from this project's; only a transfer or rename of the same repository can be followed.", 409)
		}
		receipt := map[string]any{"id": scope.ProjectID, "repository": identity.FullName, "previous_repository": previous, "outcome": "unchanged"}
		if previous == identity.FullName {
			return receipt, nil
		}
		if previous != expected {
			return nil, core.Fail("repository_changed", "The repository name changed during verification. Read the project and retry with a new key.", 409)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET repository=? WHERE id=?`, identity.FullName, scope.ProjectID); err != nil {
			return nil, err
		}
		receipt["outcome"] = "updated"
		if err := core.AppendEvent(ctx, tx, scope, "projects.repository_followed", scope.ProjectID, 1, map[string]string{"id": scope.ProjectID, "repository": identity.FullName, "previous_repository": previous}); err != nil {
			return nil, err
		}
		return receipt, nil
	})
	complete(w, result, err)
}
