// Package server exposes the bounded private coordination API.
package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/workerview"
)

type RepositoryIdentity struct {
	ID       int64
	FullName string
}
type RepositoryResolver func(context.Context, string) (RepositoryIdentity, error)
type Option func(*api)
type api struct {
	store    *core.Store
	resolver RepositoryResolver
	browser  http.Handler
}

func WithRepositoryResolver(resolver RepositoryResolver) Option {
	return func(a *api) { a.resolver = resolver }
}

// WithBrowser installs the embedded browser without changing scoped API routes.
func WithBrowser(handler http.Handler) Option {
	return func(a *api) { a.browser = handler }
}

func New(store *core.Store, options ...Option) *http.ServeMux {
	mux := http.NewServeMux()
	Register(mux, store, options...)
	return mux
}

// Register mounts base services on an HTTP mux or discovery recorder.
func Register(mux apiroutes.Registrar, store *core.Store, options ...Option) {
	a := &api{store: store}
	for _, option := range options {
		option(a)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := store.DB().PingContext(r.Context()); err != nil {
			core.WriteError(w, core.Fail("storage_unavailable", "Local storage is unavailable.", 503))
			return
		}
		core.WriteJSON(w, 200, map[string]string{"status": "ready"})
	})
	apiroutes.Client(mux).HandleFunc("GET /api/v1/instance", func(w http.ResponseWriter, r *http.Request) {
		if _, err := apiroutes.Authorize(store, r); err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, map[string]string{"instance_id": store.InstanceID()})
	})
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects", a.createProject)
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects", a.listProjects)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}", a.project)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/watched-branches", a.readWatchedBranches)
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/watched-branches", a.writeWatchedBranches)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/browser-session", a.createBrowserSession)
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/browser-session", a.currentBrowserSession)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/browser-session/renew", a.renewBrowserSession)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/browser-session/switch", a.switchBrowserSession)
	apiroutes.Private(mux).HandleFunc("DELETE /api/v1/projects/{project_id}/browser-session", a.deleteBrowserSession)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/workers", a.createWorker)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers", a.listWorkers)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}", a.worker)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/workers/{worker_id}/rename", a.renameWorker)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/presence", a.workerPresence)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/message-events", a.messageEvents)
	apiroutes.Private(mux).HandleFunc("DELETE /api/v1/projects/{project_id}", a.deleteProject)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/archive", a.archiveProject)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/restore", a.restoreProject)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/repository", a.followProjectRepository)
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/credentials", a.listCredentials)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/credentials/{credential_id}", a.addCredential)
	apiroutes.Private(mux).HandleFunc("PUT /api/v1/projects/{project_id}/credentials/{credential_id}/label", a.labelCredential)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/operator/connector-credentials", a.grantMultiProjectConnector)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/operator/browser-credentials", a.grantMultiProjectBrowserCredential)
	apiroutes.Private(mux).HandleFunc("PUT /api/v1/projects/{project_id}/credentials/{credential_id}/workers", a.replaceConnectorWorkers)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/credentials", a.grant)
	apiroutes.Private(mux).HandleFunc("DELETE /api/v1/projects/{project_id}/credentials/{credential_id}", a.revoke)
	apiroutes.Private(mux).HandleFunc("PUT /api/v1/projects/{project_id}/credentials/{credential_id}", a.replaceGrant)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/retirement", a.workerRetirement)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/workers/{worker_id}/retire", a.retireWorker)
	if a.browser != nil {
		mux.Handle("/", a.browser)
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			core.WriteError(w, core.Fail("not_found", "This API capability is unavailable.", 404))
		})
	}
}

func boundedText(value string, max int) bool {
	return value != "" && value == strings.TrimSpace(value) && len(value) <= max && utf8.ValidString(value)
}

func key(r *http.Request) (string, error) {
	return core.IdempotencyKey(r, "validation_failed")
}

func complete(w http.ResponseWriter, result any, err error) {
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, result)
}

func listQuery(r *http.Request) (url.Values, error) {
	invalid := core.Fail("validation_failed", "Use only one limit and one cursor query parameter.", 400)
	if len(r.URL.RawQuery) > 16<<10 {
		return nil, invalid
	}
	return core.QueryKeys(r, "validation_failed", "limit", "cursor")
}

type projectValue struct {
	ID           string `json:"id"`
	Handle       string `json:"handle"`
	Name         string `json:"name"`
	RepositoryID int64  `json:"github_repository_id"`
	Repository   string `json:"repository"`
	ArchivedAt   string `json:"archived_at,omitempty"`
}
type workerValue struct {
	Management *workerview.Management `json:"management,omitempty"`
	Retired    bool                   `json:"retired,omitempty"`
	ID         string                 `json:"id"`
	ProjectID  string                 `json:"project_id"`
	Name       string                 `json:"name"`
}

func (a *api) createProject(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct {
		Name            string   `json:"name"`
		Repository      string   `json:"repository"`
		Handle          string   `json:"handle,omitempty"`
		WorkerName      string   `json:"worker_name,omitempty"`
		WatchedBranches []string `json:"watched_branches,omitempty"`
	}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if !boundedText(request.Name, 200) || strings.IndexFunc(request.Name, unicode.IsControl) >= 0 || !validRepository(request.Repository) || request.Handle != "" && !core.ValidProjectHandle(request.Handle) || request.WorkerName != "" && !boundedText(request.WorkerName, 200) || request.WatchedBranches != nil && !core.ValidWatchedBranches(request.WatchedBranches) {
		core.WriteError(w, core.Fail("validation_failed", "Provide a bounded project name, an owner/repository GitHub reference, and an optional lowercase handle, an optional first worker name and up to ten distinct branch names.", 400))
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	mutation := core.Mutation{Operation: "projects.create", Target: "projects", Key: k, Request: request, Authorize: func(ctx context.Context, tx *sql.Tx) error {
		return a.store.AuthorizeProjectCreator(ctx, tx, scope)
	}}
	if receipt, found, err := a.store.Replay(r.Context(), scope, mutation); err != nil || found {
		complete(w, receipt, err)
		return
	}
	if request.Handle != "" {
		available, handleErr := a.store.ExplicitProjectHandleAvailable(r.Context(), request.Handle)
		if handleErr != nil {
			core.WriteError(w, handleErr)
			return
		}
		if !available {
			// A concurrent exact request may have created both the handle
			// and its receipt since the first replay check.
			if receipt, found, replayErr := a.store.Replay(r.Context(), scope, mutation); replayErr != nil || found {
				complete(w, receipt, replayErr)
				return
			}
			core.WriteError(w, core.Fail("project_handle_conflict", "This project handle is already in use.", 409))
			return
		}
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
		var existing string
		err := tx.QueryRowContext(ctx, "SELECT id FROM projects WHERE github_repository_id=?", identity.ID).Scan(&existing)
		if err == nil {
			if !scope.Administrative() {
				return nil, core.Fail("repository_already_configured", "This repository already belongs to a project. Ask its manager for access.", 409)
			}
			return nil, &core.Error{Code: "repository_already_configured", Message: "This repository already belongs to a project.", Status: 409, Details: map[string]string{"project_id": existing}}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		id := core.NewID("project")
		if _, err = tx.ExecContext(ctx, "INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,?,?,?)", id, request.Name, identity.ID, identity.FullName); err != nil {
			return nil, err
		}
		handle, err := core.AssignProjectHandle(ctx, tx, id, request.Name, request.Handle)
		if err != nil {
			return nil, err
		}
		if len(request.WatchedBranches) > 0 {
			if _, err = core.ReplaceWatchedBranches(ctx, tx, id, scope.PrincipalID, 0, request.WatchedBranches, time.Now()); err != nil {
				return nil, err
			}
		}
		eventScope := scope
		eventScope.ProjectID = id
		if err = core.AppendEvent(ctx, tx, eventScope, "projects.created", id, 1, map[string]string{"id": id}); err != nil {
			return nil, err
		}
		receipt := map[string]any{"id": id, "handle": handle, "revision": 1, "outcome": "created"}
		manager, err := a.store.GrantProjectCreator(ctx, tx, scope, id)
		if err != nil {
			return nil, err
		}
		if manager != "" {
			receipt["manager_credential_id"] = manager
		}
		if request.WorkerName != "" {
			worker, err := core.InsertWorker(ctx, tx, eventScope, request.WorkerName)
			if err != nil {
				return nil, err
			}
			receipt["worker_id"] = worker
		}
		return receipt, nil
	})
	complete(w, result, err)
}

func (a *api) project(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var value projectValue
	err = a.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT p.id,h.handle,p.name,p.github_repository_id,p.repository,COALESCE(a.archived_at, '') FROM projects p JOIN project_handles h ON h.project_id=p.id LEFT JOIN project_archives a ON a.project_id=p.id WHERE p.id=?", scope.ProjectID).Scan(&value.ID, &value.Handle, &value.Name, &value.RepositoryID, &value.Repository, &value.ArchivedAt)
	})
	if err == nil && value.Name == "" {
		value.Name = value.Handle
	}
	complete(w, value, err)
}

func (a *api) listProjects(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if len(r.URL.RawQuery) > 16<<10 {
		core.WriteError(w, core.Fail("validation_failed", "Use only one limit and one cursor query parameter.", 400))
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "limit", "cursor", "include_archived")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	includeArchived := query.Get("include_archived") == "true"
	if _, set := query["include_archived"]; set && !includeArchived {
		core.WriteError(w, core.Fail("validation_failed", "Use include_archived=true to include archived projects.", 400))
		return
	}
	limit, err := core.PageLimit(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	feed := "projects"
	if includeArchived {
		feed = "projects:archived"
	}
	after, err := a.store.ParseCursor(scope, feed, query.Get("cursor"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	values := make([]projectValue, 0, limit+1)
	err = a.store.ReadProjectList(r.Context(), scope, func(ctx context.Context, tx *sql.Tx, credential string) error {
		rows, err := tx.QueryContext(ctx, `SELECT p.id,h.handle,p.name,p.github_repository_id,p.repository,COALESCE(a.archived_at,'')
			FROM projects p JOIN project_handles h ON h.project_id=p.id LEFT JOIN project_archives a ON a.project_id=p.id
			WHERE p.id>? AND (?='' OR EXISTS(SELECT 1 FROM grants g WHERE g.credential_id=? AND g.project_id=p.id AND g.can_read=1))
			AND (? OR a.project_id IS NULL) ORDER BY p.id LIMIT ?`, after, credential, credential, includeArchived, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value projectValue
			if err = rows.Scan(&value.ID, &value.Handle, &value.Name, &value.RepositoryID, &value.Repository, &value.ArchivedAt); err != nil {
				return err
			}
			values = append(values, value)
		}
		return rows.Err()
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	more := len(values) > limit
	cursor := ""
	if more {
		values = values[:limit]
		cursor = a.store.Cursor(scope, feed, values[len(values)-1].ID)
	}
	core.WriteJSON(w, 200, struct {
		Items   []projectValue `json:"items"`
		Cursor  string         `json:"cursor,omitempty"`
		HasMore bool           `json:"has_more"`
	}{values, cursor, more})
}

func (a *api) createWorker(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct {
		Name string `json:"name"`
	}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if !boundedText(request.Name, 200) {
		core.WriteError(w, core.Fail("validation_failed", "Provide a bounded worker name without surrounding whitespace.", 400))
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.create", Target: "workers", Key: k, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		id, err := core.InsertWorker(ctx, tx, scope, request.Name)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "revision": 1, "outcome": "created"}, nil
	})
	complete(w, result, err)
}

func (a *api) listWorkers(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if len(r.URL.RawQuery) > 16<<10 {
		core.WriteError(w, core.Fail("validation_failed", "Worker list query is too large.", 400))
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "limit", "cursor", "include_retired", "presentation_revision")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	includeRetired := query.Get("include_retired") == "true"
	if _, exists := query["include_retired"]; exists && !includeRetired {
		core.WriteError(w, core.Fail("validation_failed", "Use include_retired=true to include archived workers.", 400))
		return
	}
	limit, err := core.PageLimit(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	legacyFilter := "workers"
	if includeRetired {
		legacyFilter += ":include_retired"
	}
	cursorIn := query.Get("cursor")
	expectedRevision, bindPresentation := int64(0), query.Has("presentation_revision")
	if bindPresentation {
		raw := query.Get("presentation_revision")
		revision, parseErr := strconv.ParseInt(raw, 10, 64)
		if cursorIn != "" || parseErr != nil || revision < 0 || strconv.FormatInt(revision, 10) != raw {
			core.WriteError(w, core.Fail("validation_failed", "Use a valid presentation revision only for the first worker page.", http.StatusBadRequest))
			return
		}
		expectedRevision = revision
	}
	// Validate the cursor signature, scope and filter family before reading
	// appearance. The configured order still binds the exact display filter.
	displayFilterBytes := len(presentation.WorkerOrderCursorKind(legacyFilter, "[]")) - len(legacyFilter)
	cursorFilter, after, err := a.store.ParseExtendedFilterCursor(scope, cursorIn, legacyFilter, displayFilterBytes, func(filter string) bool {
		return filter == legacyFilter || presentation.IsWorkerOrderCursorKind(legacyFilter, filter)
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	filter := cursorFilter
	legacy := cursorFilter == legacyFilter
	values := make([]workerValue, 0, limit+1)
	err = a.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		scan := func(statement string, args ...any) error {
			rows, err := tx.QueryContext(ctx, statement, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var value workerValue
				if err := rows.Scan(&value.ID, &value.ProjectID, &value.Name, &value.Retired); err != nil {
					return err
				}
				values = append(values, value)
			}
			return rows.Err()
		}
		var order string
		if !legacy {
			var readErr error
			var revision int64
			order, revision, readErr = presentation.WorkerOrderSnapshot(ctx, tx, scope.ProjectID)
			if bindPresentation && readErr == nil && revision != expectedRevision {
				return core.Fail("project_presentation_revision_conflict", "The worker page presentation changed. Refresh presentation and retry.", http.StatusConflict)
			}
			if readErr != nil {
				var failure *core.Error
				if bindPresentation || cursorIn != "" || !errors.As(readErr, &failure) || failure.Code != "storage_unavailable" {
					return readErr
				}
				// Appearance corruption must not hide the workers. Start a
				// stable legacy walk; never change the order of an existing
				// display cursor or mask a raw storage error.
				legacy, filter = true, legacyFilter
			}
		}
		var activeDisplay bool
		if !includeRetired {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata WHERE key='schema:project_presentation' AND value='3')`).Scan(&activeDisplay); err != nil {
				return err
			}
		}
		if legacy {
			if activeDisplay {
				return scan(`SELECT id,project_id,name,0 FROM active_worker_display WHERE project_id=? AND id>? ORDER BY id LIMIT ?`, scope.ProjectID, after, limit+1)
			}
			return scan(`SELECT w.id,w.project_id,w.name,EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id) FROM workers w WHERE w.project_id=? AND w.id>? AND (? OR NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)) ORDER BY w.id LIMIT ?`, scope.ProjectID, after, includeRetired, limit+1)
		}
		filter = presentation.WorkerOrderCursorKind(legacyFilter, order)
		if cursorIn != "" && cursorFilter != filter {
			return core.CursorMismatch()
		}
		var anchorName, alphabeticalAfter string
		anchorRank := -1
		if after != "" {
			err := tx.QueryRowContext(ctx, `SELECT lower(w.name),
			 COALESCE((SELECT CAST(p.key AS INTEGER) FROM json_each(?) p WHERE p.value=w.id),?)
			 FROM workers w WHERE w.project_id=? AND w.id=?`, order, presentation.UnconfiguredWorkerRank, scope.ProjectID, after).Scan(&anchorName, &anchorRank)
			if errors.Is(err, sql.ErrNoRows) {
				// A missing anchor ends the live walk, as before.
				return nil
			}
			if err != nil {
				return err
			}
			if anchorRank == presentation.UnconfiguredWorkerRank {
				alphabeticalAfter = after
			}
		}
		if order != "[]" && anchorRank < presentation.UnconfiguredWorkerRank {
			if err := scan(presentation.ConfiguredWorkerPageSQL, order, scope.ProjectID, anchorRank, includeRetired, limit+1); err != nil {
				return err
			}
		}
		scanAlphabetical := func(seek *presentation.WorkerDisplaySeek) error {
			remaining := limit + 1 - len(values)
			if remaining == 0 {
				return nil
			}
			if activeDisplay {
				statement, args := presentation.ActiveAlphabeticalWorkerPageSQL(scope.ProjectID, seek, remaining, order)
				return scan(statement, args...)
			}
			statement, args := presentation.AlphabeticalWorkerPageSQL(scope.ProjectID, includeRetired, seek, remaining, order)
			return scan(statement, args...)
		}
		if alphabeticalAfter == "" {
			return scanAlphabetical(nil)
		}
		// Seek the remaining same-name IDs before scanning later names.
		// The ranges are disjoint and share the same snapshot and lookahead.
		if err := scanAlphabetical(&presentation.WorkerDisplaySeek{Name: anchorName, After: alphabeticalAfter}); err != nil {
			return err
		}
		return scanAlphabetical(&presentation.WorkerDisplaySeek{Name: anchorName})

	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	more := len(values) > limit
	cursor := ""
	if more {
		values = values[:limit]
		cursor = a.store.Cursor(scope, filter, values[len(values)-1].ID)
	}
	core.WriteJSON(w, 200, struct {
		Items   []workerValue `json:"items"`
		Cursor  string        `json:"cursor,omitempty"`
		HasMore bool          `json:"has_more"`
	}{values, cursor, more})
}

func (a *api) worker(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var value workerValue
	err = a.store.DB().QueryRowContext(r.Context(), "SELECT id,project_id,name,EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id) FROM workers w WHERE project_id=? AND id=?", scope.ProjectID, r.PathValue("worker_id")).Scan(&value.ID, &value.ProjectID, &value.Name, &value.Retired)
	if errors.Is(err, sql.ErrNoRows) {
		err = core.Fail("not_found", "The worker is unavailable in this project.", 404)
	}
	complete(w, value, err)
}
