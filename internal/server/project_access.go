package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (a *api) archiveProject(w http.ResponseWriter, r *http.Request) {
	a.changeProjectArchive(w, r, true)
}

func (a *api) restoreProject(w http.ResponseWriter, r *http.Request) {
	a.changeProjectArchive(w, r, false)
}

func (a *api) changeProjectArchive(w http.ResponseWriter, r *http.Request, archive bool) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct{}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	operation := "projects.restore"
	if archive {
		operation = "projects.archive"
	}
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: operation, Target: scope.ProjectID, Key: k, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		archived, at, err := core.ProjectArchived(ctx, tx, scope.ProjectID)
		if err != nil {
			return nil, err
		}
		receipt := map[string]any{"id": scope.ProjectID, "outcome": "unchanged", "archived": archived}
		if archived == archive {
			if archived {
				receipt["archived_at"] = at
			}
			return receipt, nil
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		event := "projects.restored"
		if archive {
			event = "projects.archived"
			_, err = tx.ExecContext(ctx, `INSERT INTO project_archives(project_id,archived_at,actor_id) VALUES(?,?,?)`, scope.ProjectID, now, scope.PrincipalID)
			receipt["archived_at"] = now
			receipt["outcome"] = "archived"
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM project_archives WHERE project_id=?`, scope.ProjectID)
			receipt["outcome"] = "restored"
		}
		if err != nil {
			return nil, err
		}
		receipt["archived"] = archive
		if err = core.AppendEvent(ctx, tx, scope, event, scope.ProjectID, 1, map[string]string{"id": scope.ProjectID}); err != nil {
			return nil, err
		}
		return receipt, nil
	})
	complete(w, result, err)
}

// deleteProject permanently removes a project and everything in it after a
// full database snapshot. The caller confirms by repeating the handle.
func (a *api) deleteProject(w http.ResponseWriter, r *http.Request) {
	base, err := a.store.Authenticate(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct {
		ConfirmHandle string `json:"confirm_handle"`
	}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	// The receipt lives outside the deleted project, keyed by its ID, so an
	// exact retry after success still finds it once the project is gone.
	mutation := core.Mutation{Operation: "projects.delete", Target: base.ProjectID, Key: k, Request: request}
	if receipt, found, err := a.store.Replay(r.Context(), base.ProjectlessScope(), mutation); err != nil || found {
		complete(w, receipt, err)
		return
	}
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var handle string
	if err = a.store.DB().QueryRowContext(r.Context(), `SELECT handle FROM project_handles WHERE project_id=?`, scope.ProjectID).Scan(&handle); err != nil {
		core.WriteError(w, err)
		return
	}
	if request.ConfirmHandle != handle {
		core.WriteError(w, core.Fail("confirmation_mismatch", "Confirm deletion by sending this project's handle as confirm_handle.", 400))
		return
	}
	receiptScope := scope.ProjectlessScope()
	// A client that stops waiting must not leave a half-finished deletion:
	// the snapshot and the deletion run to completion on their own deadline.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute)
	defer cancel()
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(11 * time.Minute)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		core.WriteError(w, err)
		return
	}
	snapshot, err := a.store.SnapshotBeforeProjectDeletion(ctx, scope.ProjectID, handle)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	mutation.Budget = time.Minute
	result, err := a.store.Mutate(ctx, receiptScope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := a.store.AuthorizeProjectLifecycle(ctx, tx, scope); err != nil {
			return nil, err
		}
		caller, err := a.store.CallerCredentialID(ctx, tx, scope)
		if err != nil {
			return nil, err
		}
		removed, err := core.DeleteProjectRows(ctx, tx, scope.ProjectID, caller)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": scope.ProjectID, "handle": handle, "outcome": "deleted", "rows_removed": removed, "snapshot": "project-deletions/" + snapshot}, nil
	})
	complete(w, result, err)
}

type projectCredential struct {
	ID          string   `json:"id"`
	Label       string   `json:"label,omitempty"`
	Kind        string   `json:"kind"`
	Permissions []string `json:"permissions"`
	WorkerIDs   []string `json:"worker_ids,omitempty"`
	CreatedAt   string   `json:"created_at,omitempty"`
	LastUsedAt  string   `json:"last_used_at,omitempty"`
	OAuthClient string   `json:"oauth_client,omitempty"`
	Yours       bool     `json:"yours,omitempty"`
	// OtherProjects lists the handles of this credential's other projects
	// that the caller can also read, to tell credentials apart.
	OtherProjects       []string `json:"other_projects,omitempty"`
	OtherProjectsCursor string   `json:"other_projects_cursor,omitempty"`
}

const projectCredentialPageSize = 32

// listCredentials shows a project manager a page of active credential grants.
func (a *api) listCredentials(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "cursor", "credential_id")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var rawCursor, next string
	if values, present := query["cursor"]; present {
		if len(values) != 1 || values[0] == "" {
			core.WriteError(w, core.CursorMismatch())
			return
		}
		rawCursor = values[0]
	}
	id := query.Get("credential_id")
	if query.Has("credential_id") && (id == "" || len(id) > 128 || rawCursor == "") {
		core.WriteError(w, core.Fail("validation_failed", "A credential ID requires its other-projects cursor.", 400))
		return
	}
	const sharedSize, responseLimit = 32, 256 << 10
	items := make([]projectCredential, 0, projectCredentialPageSize+1)
	err = a.store.ReadRetainedProjectCredentials(r.Context(), scope, func(ctx context.Context, tx *sql.Tx, caller string) error {
		instanceAdmin, err := core.IsInstanceAdministrator(ctx, tx, scope)
		if err != nil {
			return err
		}
		filter := "project.credentials:" + caller
		sharedFilter := func(credential string) string { return "project.shared:" + caller + ":" + credential }
		if id != "" {
			filter = sharedFilter(id)
		}
		after, err := a.store.ParseCursor(scope, filter, rawCursor)
		if err != nil {
			return err
		}
		afterID := after
		if id != "" {
			afterID = ""
		}
		const oauthClient = `COALESCE((SELECT oc.client_name FROM oauth_grants o JOIN oauth_clients oc ON oc.client_id=o.client_id WHERE o.credential_id=c.id AND o.revoked=0 LIMIT 1),'')`
		rows, err := tx.QueryContext(ctx, `SELECT c.id,g.can_read,g.can_write,g.can_manage,
			EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id),`+oauthClient+`,
			COALESCE((SELECT l.label FROM credential_labels l WHERE l.credential_id=c.id),''),
			COALESCE(d.created_at,''),COALESCE(d.last_used_at,'')
			FROM grants g JOIN credentials c ON c.id=g.credential_id LEFT JOIN credential_dates d ON d.credential_id=c.id
			WHERE g.project_id=? AND c.is_admin=0 AND c.revoked=0 AND g.can_read=1 AND c.id>? AND (?='' OR c.id=?) ORDER BY c.id LIMIT ?`, scope.ProjectID, afterID, id, id, projectCredentialPageSize+1)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item projectCredential
			var read, write, manage int
			var connector bool
			if err = rows.Scan(&item.ID, &read, &write, &manage, &connector, &item.OAuthClient, &item.Label, &item.CreatedAt, &item.LastUsedAt); err != nil {
				rows.Close()
				return err
			}
			item.Permissions = []string{"read"}
			if write == 1 {
				item.Permissions = append(item.Permissions, "write")
			}
			if manage == 1 {
				item.Permissions = append(item.Permissions, "manage")
			}
			item.Kind = "personal"
			if connector {
				item.Kind = "connector"
			}
			item.Yours = item.ID == caller
			items = append(items, item)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		if id != "" && len(items) != 1 {
			return core.Fail("not_found", "The active credential grant is unavailable in this project.", 404)
		}
		if len(items) > projectCredentialPageSize {
			items = items[:projectCredentialPageSize]
			next = a.store.Cursor(scope, filter, items[projectCredentialPageSize-1].ID)
		}
		for i := range items {
			workers, err := queryStrings(ctx, tx, `SELECT worker_id FROM connector_credentials WHERE credential_id=? AND project_id=? ORDER BY worker_id`, items[i].ID, scope.ProjectID)
			if err != nil {
				return err
			}
			items[i].WorkerIDs = workers
			afterHandle := ""
			if id != "" {
				afterHandle = after
			}
			others, err := queryStrings(ctx, tx, `SELECT h.handle FROM grants g JOIN project_handles h ON h.project_id=g.project_id
				WHERE g.credential_id=? AND g.project_id<>? AND g.can_read=1
				AND (?
					OR EXISTS(SELECT 1 FROM grants mine WHERE mine.credential_id=? AND mine.project_id=g.project_id AND mine.can_read=1))
				AND h.handle>? ORDER BY h.handle LIMIT ?`, items[i].ID, scope.ProjectID, instanceAdmin, caller, afterHandle, sharedSize+1)
			if err != nil {
				return err
			}
			if len(others) > sharedSize {
				others = others[:sharedSize]
				items[i].OtherProjectsCursor = a.store.Cursor(scope, sharedFilter(items[i].ID), others[sharedSize-1])
			}
			items[i].OtherProjects = others
		}
		return nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	out := struct {
		Items  []projectCredential `json:"items"`
		Cursor string              `json:"cursor,omitempty"`
	}{items, next}
	body, err := json.Marshal(out)
	if err != nil || len(body)+1 > responseLimit {
		core.WriteError(w, core.Fail("credential_page_limit", "Credential metadata exceeds the supported page size.", 409))
		return
	}
	core.WriteJSON(w, 200, out)
}

func queryStrings(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// addCredential gives an existing credential (a login or a connector,
// including an OAuth app) access to this project without a new token.
func (a *api) addCredential(w http.ResponseWriter, r *http.Request) {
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
		Permissions []string `json:"permissions"`
		WorkerIDs   []string `json:"worker_ids,omitempty"`
	}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	permissions, normalized, err := permissionSet(request.Permissions)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	request.Permissions = normalized
	if len(request.WorkerIDs) > core.MaxConnectorWorkers {
		core.WriteError(w, core.Fail("validation_failed", "Select one to sixteen workers, or [\"*\"] for all workers.", 400))
		return
	}
	workers := slices.Clone(request.WorkerIDs)
	slices.Sort(workers)
	for i, id := range workers {
		if !boundedText(id, 128) || id == core.AllWorkers && len(workers) != 1 || i > 0 && workers[i-1] == id {
			core.WriteError(w, core.Fail("validation_failed", "Select one to sixteen distinct workers, or [\"*\"] for all workers.", 400))
			return
		}
	}
	request.WorkerIDs = workers
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("credential_id")
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "credentials.add", Target: id, Key: k, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		connector, err := a.store.CredentialMayJoin(ctx, tx, scope, id)
		if err != nil {
			return nil, err
		}
		// A personal login stays untied, so with read and write it acts as every
		// worker here. The manager has to say so with ["*"].
		everyWorker := !connector && permissions.write == 1 && permissions.manage == 0
		switch {
		case connector && len(workers) == 0:
			return nil, core.Fail("validation_failed", "This credential is a connector: select the workers it may act as here (worker_ids), or [\"*\"].", 400)
		case everyWorker && len(workers) == 0:
			return nil, core.Fail("login_worker_required", "This login names no worker, so with read and write it would act as every worker here. Set worker_ids to [\"*\"] to allow that, or make a new login that names one worker.", 400)
		case !connector && len(workers) > 0 && !(everyWorker && workers[0] == core.AllWorkers):
			return nil, core.Fail("validation_failed", "This credential is a personal login, so it cannot be tied to workers here. Omit worker_ids, or use [\"*\"] with read and write.", 400)
		}
		var read, write, manage int
		err = tx.QueryRowContext(ctx, `SELECT can_read,can_write,can_manage FROM grants WHERE credential_id=? AND project_id=?`, id, scope.ProjectID).Scan(&read, &write, &manage)
		previous := err == nil
		if !previous && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if previous && (read == 1 || write == 1 || manage == 1) {
			return nil, core.Fail("credential_already_granted", "This credential already has access here; change it with the permissions update instead.", 409)
		}
		if err := validateNewConnectorManagement(connector, 0, permissions.manage); err != nil {
			return nil, err
		}
		if connector {
			// Use the same retained binding grain as the insert trigger.
			// A withdrawn project's retained binding already owns a slot.
			var atLimit bool
			if err := tx.QueryRowContext(ctx, `SELECT
				NOT EXISTS(SELECT 1 FROM connector_credentials WHERE credential_id=? AND project_id=?)
				AND (SELECT count(DISTINCT project_id) FROM connector_credentials WHERE credential_id=?)>=?`,
				id, scope.ProjectID, id, core.MaxConnectorProjects).Scan(&atLimit); err != nil {
				return nil, err
			}
			if atLimit {
				return nil, core.Fail("connector_project_limit", "This connector has reached its retained project binding limit.", http.StatusConflict)
			}
		}
		if previous {
			// The previous grant was withdrawn. Retire any stale events
			// retained from before this lifecycle check, before regrant.
			if err = core.RetireLostConnectorEventSubscriptions(ctx, tx, id, scope.ProjectID); err != nil {
				return nil, err
			}
			// A revoked grant row comes back to life with the new permissions.
			if _, err = tx.ExecContext(ctx, `DELETE FROM connector_credentials WHERE credential_id=? AND project_id=?`, id, scope.ProjectID); err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `UPDATE grants SET can_read=?,can_write=?,can_manage=? WHERE credential_id=? AND project_id=?`, permissions.read, permissions.write, permissions.manage, id, scope.ProjectID)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,?,?,?)`, id, scope.ProjectID, permissions.read, permissions.write, permissions.manage)
		}
		if err != nil {
			return nil, err
		}
		for _, worker := range workers {
			if !connector {
				break // Personal confirmation is not a connector binding.
			}
			if err = core.BindConnectorCredential(ctx, tx, id, scope.ProjectID, worker); err != nil {
				return nil, err
			}
		}
		event := map[string]any{"id": id, "permissions": request.Permissions}
		if len(workers) > 0 {
			event["worker_ids"] = workers
		}
		if err = core.AppendEvent(ctx, tx, scope, "credentials.added", id, 1, event); err != nil {
			return nil, err
		}
		receipt := map[string]any{"id": id, "project_id": scope.ProjectID, "outcome": "added", "permissions": request.Permissions}
		if len(workers) > 0 {
			receipt["worker_ids"] = workers
		}
		return receipt, nil
	})
	complete(w, result, err)
}

// labelCredential sets or clears the display label of a credential that has
// access to this project. The label is instance-wide and grants nothing.
func (a *api) labelCredential(w http.ResponseWriter, r *http.Request) {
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
		Label *string `json:"label"`
	}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if request.Label == nil {
		core.WriteError(w, core.Fail("validation_failed", "Provide a label string; use an empty string to clear it.", 400))
		return
	}
	label := *request.Label
	if label != "" && (!boundedText(label, 80) || strings.IndexFunc(label, unicode.IsControl) >= 0) {
		core.WriteError(w, core.Fail("validation_failed", "Use a label of 1-80 UTF-8 bytes without control characters or surrounding whitespace, or an empty label to clear it.", 400))
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("credential_id")
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "credentials.label", Target: id, Key: k, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(l.label,'')
			FROM grants g JOIN credentials c ON c.id=g.credential_id
			LEFT JOIN credential_labels l ON l.credential_id=c.id
			WHERE g.credential_id=? AND g.project_id=? AND g.can_read=1 AND c.revoked=0 AND c.is_admin=0`,
			id, scope.ProjectID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, core.Fail("not_found", "The active credential grant is unavailable in this project.", 404)
		}
		if err != nil {
			return nil, err
		}
		if current == label {
			receipt := map[string]any{"id": id, "outcome": "unchanged"}
			if label != "" {
				receipt["label"] = label
			}
			return receipt, nil
		}
		if label == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM credential_labels WHERE credential_id=?`, id)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO credential_labels(credential_id,label,updated_at,actor_id) VALUES(?,?,?,?) ON CONFLICT(credential_id) DO UPDATE SET label=excluded.label,updated_at=excluded.updated_at,actor_id=excluded.actor_id`, id, label, time.Now().UTC().Format(time.RFC3339Nano), scope.PrincipalID)
		}
		if err != nil {
			return nil, err
		}
		if err = core.AppendEvent(ctx, tx, scope, "credentials.labeled", id, 1, map[string]string{"id": id}); err != nil {
			return nil, err
		}
		receipt := map[string]any{"id": id, "outcome": "labeled"}
		if label == "" {
			receipt["outcome"] = "cleared"
		} else {
			receipt["label"] = label
		}
		return receipt, nil
	})
	complete(w, result, err)
}

func (a *api) readWatchedBranches(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var out core.WatchedBranches
	err = a.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		out, err = core.ReadWatchedBranches(ctx, tx, scope.ProjectID)
		return err
	})
	complete(w, out, err)
}

func (a *api) writeWatchedBranches(w http.ResponseWriter, r *http.Request) {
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
		ExpectedRevision *int64   `json:"expected_revision"`
		Branches         []string `json:"branches"`
	}
	// Ten 200-byte names can require 12,000 bytes of JSON text before the
	// request envelope when the encoder escapes allowed ASCII characters.
	if err = core.ReadJSONLimit(w, r, &request, 16<<10); err != nil {
		core.WriteError(w, err)
		return
	}
	if request.ExpectedRevision == nil || *request.ExpectedRevision < 0 || *request.ExpectedRevision == math.MaxInt64 || !core.ValidWatchedBranches(request.Branches) {
		core.WriteError(w, core.Fail("validation_failed", "Give a valid expected_revision and zero to ten distinct plain branch names.", 400))
		return
	}
	k, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "project.watched_branches.replace", Target: scope.ProjectID, Key: k, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		return core.ReplaceWatchedBranches(ctx, tx, scope.ProjectID, scope.PrincipalID, *request.ExpectedRevision, request.Branches, time.Now())
	})
	complete(w, result, err)
}
