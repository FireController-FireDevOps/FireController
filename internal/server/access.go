package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type projectPermissions struct{ read, write, manage int }

func permissionSet(values []string) (projectPermissions, []string, error) {
	var p projectPermissions
	invalid := func() (projectPermissions, []string, error) {
		return projectPermissions{}, nil, core.Fail("validation_failed", "Permissions must be unique read/write/manage values and include read or manage.", 400)
	}
	if len(values) > 3 {
		return invalid()
	}
	for _, value := range values {
		switch value {
		case "read":
			if p.read != 0 {
				return invalid()
			}
			p.read = 1
		case "write":
			if p.write != 0 {
				return invalid()
			}
			p.write = 1
		case "manage":
			if p.manage != 0 {
				return invalid()
			}
			p.manage = 1
		default:
			return invalid()
		}
	}
	if p.manage == 1 {
		p.read, p.write = 1, 1
	}
	if p.read != 1 {
		return invalid()
	}
	return p, p.values(), nil
}

func (p projectPermissions) values() []string {
	values := []string{}
	if p.read == 1 {
		values = append(values, "read")
	}
	if p.write == 1 {
		values = append(values, "write")
	}
	if p.manage == 1 {
		values = append(values, "manage")
	}
	return values
}

func validCredentialHash(value string) bool {
	hash, err := hex.DecodeString(value)
	return err == nil && len(hash) == sha256.Size && value == strings.ToLower(value)
}

func createGrantCredential(ctx context.Context, tx *sql.Tx, digest string) (id, principal string, err error) {
	var existing string
	err = tx.QueryRowContext(ctx, "SELECT id FROM credentials WHERE token_sha256=?", digest).Scan(&existing)
	if err == nil {
		return "", "", core.Fail("credential_already_configured", "Use a distinct client credential for a new grant.", 409)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	used, err := core.RetainedOAuthAccessDigestExists(ctx, tx, digest)
	if err != nil {
		return "", "", err
	}
	if used {
		return "", "", core.Fail("credential_already_configured", "Use a distinct client credential for a new grant.", 409)
	}
	id, principal = core.NewID("credential"), core.NewID("principal")
	_, err = tx.ExecContext(ctx, "INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES(?,?,?,0,0)", id, principal, digest)
	return id, principal, err
}

func validateNewConnectorManagement(connectorBound bool, currentManage, requestedManage int) error {
	if connectorBound && currentManage == 0 && requestedManage != 0 {
		return core.Fail("validation_failed", "A connector grant cannot add project management permission.", 400)
	}
	return nil
}

func (a *api) grant(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct {
		TokenSHA256       string          `json:"token_sha256"`
		Permissions       []string        `json:"permissions"`
		ConnectorWorkerID json.RawMessage `json:"connector_worker_id,omitempty"`
		AnyWorker         bool            `json:"any_worker,omitempty"`
	}
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if !validCredentialHash(request.TokenSHA256) {
		core.WriteError(w, core.Fail("validation_failed", "Provide the lowercase SHA-256 hash of a client credential.", 400))
		return
	}
	permissions, normalized, err := permissionSet(request.Permissions)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var connectorWorker string
	if request.ConnectorWorkerID != nil {
		if json.Unmarshal(request.ConnectorWorkerID, &connectorWorker) != nil || !boundedText(connectorWorker, 128) {
			core.WriteError(w, core.Fail("validation_failed", "Select one active connector worker.", 400))
			return
		}
		request.ConnectorWorkerID, _ = json.Marshal(connectorWorker)
	}
	if connectorWorker != "" && request.AnyWorker {
		core.WriteError(w, core.Fail("validation_failed", "Choose connector_worker_id or any_worker, not both.", 400))
		return
	}
	// A read and write login is what an agent uses. It acts as one worker unless
	// the manager says otherwise, so agents cannot act as each other by default.
	if connectorWorker == "" && !request.AnyWorker && permissions.write == 1 && permissions.manage == 0 {
		core.WriteError(w, core.Fail("login_worker_required", "Name the worker this login acts as in connector_worker_id, or set any_worker to let it act as every worker.", 400))
		return
	}
	request.Permissions = normalized
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "credentials.grant", Target: "credentials", Key: k, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := validateNewConnectorManagement(connectorWorker != "", 0, permissions.manage); err != nil {
			return nil, err
		}
		id, principal, err := createGrantCredential(ctx, tx, request.TokenSHA256)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,?,?,?)", id, scope.ProjectID, permissions.read, permissions.write, permissions.manage); err != nil {
			return nil, err
		}
		event := map[string]any{"id": id, "principal_id": principal, "permissions": request.Permissions}
		receipt := map[string]string{"id": id, "principal_id": principal, "project_id": scope.ProjectID, "outcome": "granted"}
		if connectorWorker != "" {
			if err = core.BindConnectorCredential(ctx, tx, id, scope.ProjectID, connectorWorker); err != nil {
				return nil, err
			}
			event["connector_worker_id"], receipt["connector_worker_id"] = connectorWorker, connectorWorker
		}
		if request.AnyWorker {
			event["any_worker"] = true
		}
		if err = core.AppendEvent(ctx, tx, scope, "credentials.granted", id, 1, event); err != nil {
			return nil, err
		}
		return receipt, nil
	})
	complete(w, result, err)
}

func (a *api) replaceGrant(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var wire struct {
		ExpectedPermissions *[]string `json:"expected_permissions"`
		Permissions         *[]string `json:"permissions"`
		ConnectorWorkerID   *string   `json:"connector_worker_id,omitempty"`
		AnyWorker           bool      `json:"any_worker,omitempty"`
	}
	if err = core.ReadJSON(w, r, &wire); err != nil {
		core.WriteError(w, err)
		return
	}
	if wire.ExpectedPermissions == nil || wire.Permissions == nil {
		core.WriteError(w, core.Fail("validation_failed", "Provide expected_permissions and permissions arrays.", 400))
		return
	}
	_, expected, err := permissionSet(*wire.ExpectedPermissions)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	next, permissions, err := permissionSet(*wire.Permissions)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var connectorWorker string
	if wire.ConnectorWorkerID != nil {
		connectorWorker = *wire.ConnectorWorkerID
		if !boundedText(connectorWorker, 128) || wire.AnyWorker {
			core.WriteError(w, core.Fail("validation_failed", "Choose one active worker in connector_worker_id, or any_worker, not both.", 400))
			return
		}
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("credential_id")
	input := struct {
		ExpectedPermissions []string `json:"expected_permissions"`
		Permissions         []string `json:"permissions"`
		ConnectorWorkerID   string   `json:"connector_worker_id,omitempty"`
		AnyWorker           bool     `json:"any_worker,omitempty"`
	}{expected, permissions, connectorWorker, wire.AnyWorker}
	value, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "credentials.permissions.replace", Target: id, Key: k, Request: input}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		var previous projectPermissions
		var connectorBound bool
		err := tx.QueryRowContext(ctx, `SELECT g.can_read,g.can_write,g.can_manage,
			EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=g.credential_id AND b.project_id=g.project_id)
			FROM grants g JOIN credentials c ON c.id=g.credential_id
			WHERE c.id=? AND g.project_id=? AND c.is_admin=0 AND c.revoked=0 AND g.can_read=1`, id, scope.ProjectID).
			Scan(&previous.read, &previous.write, &previous.manage, &connectorBound)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, core.Fail("not_found", "The active credential grant is unavailable in this project.", 404)
		}
		if err != nil {
			return nil, err
		}
		current := previous.values()
		if !slices.Equal(current, expected) {
			return nil, &core.Error{Code: "credential_permissions_changed", Message: "The credential permissions changed; compare the returned current_permissions with the intended change before retrying.", Status: 409, Details: map[string]any{"credential_id": id, "current_permissions": current}}
		}
		// Giving a read-only login write is the same choice as making a new read
		// and write login. A login already tied to workers keeps them.
		var tied, elsewhere bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connector_credentials WHERE credential_id=?),
EXISTS(SELECT 1 FROM grants WHERE credential_id=? AND project_id<>? AND can_read=1)`, id, id, scope.ProjectID).Scan(&tied, &elsewhere); err != nil {
			return nil, err
		}
		choosing := !tied && previous.write == 0 && next.write == 1 && next.manage == 0
		chosen := connectorWorker != "" || wire.AnyWorker
		if choosing && !chosen {
			return nil, core.Fail("login_worker_required", "Name the worker this login acts as in connector_worker_id, or set any_worker to let it act as every worker.", 400)
		}
		if chosen && !choosing {
			return nil, core.Fail("validation_failed", "connector_worker_id and any_worker apply only when a read-only login that names no worker is given read and write.", 400)
		}
		// Naming a worker ties the login everywhere, which would cut off its
		// other projects.
		if connectorWorker != "" && elsewhere {
			return nil, core.Fail("validation_failed", "This login also reaches other projects, so it cannot be tied to one worker here. Make a new login for the agent, or set any_worker.", 400)
		}
		outcome := "unchanged"
		if err := validateNewConnectorManagement(connectorBound, previous.manage, next.manage); err != nil {
			return nil, err
		}
		if !slices.Equal(current, permissions) {
			if previous.manage == 1 && next.manage == 0 {
				if err = keepsManager(ctx, tx, scope.ProjectID, id); err != nil {
					return nil, err
				}
			}
			if _, err = tx.ExecContext(ctx, `UPDATE grants SET can_read=?,can_write=?,can_manage=? WHERE credential_id=? AND project_id=?`, next.read, next.write, next.manage, id, scope.ProjectID); err != nil {
				return nil, err
			}
			event := map[string]any{"id": id, "previous_permissions": current, "permissions": permissions}
			if connectorWorker != "" {
				if err = core.BindConnectorCredential(ctx, tx, id, scope.ProjectID, connectorWorker); err != nil {
					return nil, err
				}
				event["connector_worker_id"] = connectorWorker
			}
			if wire.AnyWorker {
				event["any_worker"] = true
			}
			if err = core.AppendEvent(ctx, tx, scope, "credentials.permissions_changed", id, 1, event); err != nil {
				return nil, err
			}
			outcome = "updated"
		}
		return map[string]any{"id": id, "project_id": scope.ProjectID, "outcome": outcome, "permissions": permissions}, nil
	})
	complete(w, value, err)
}

// keepsManager refuses a change that would leave a project with nobody who can
// manage it. Without a manager, only the instance administrator could give
// anyone access again. A connected app does not count as the one that stays:
// the app itself can end its connection at any time.
func keepsManager(ctx context.Context, tx *sql.Tx, project, leaving string) error {
	var stays bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM grants g JOIN credentials c ON c.id=g.credential_id
		WHERE g.project_id=? AND g.credential_id<>? AND g.can_manage=1 AND c.revoked=0 AND c.is_admin=0
		AND NOT EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id))`, project, leaving).Scan(&stays); err != nil {
		return err
	}
	if stays {
		return nil
	}
	return core.Fail("last_manager", "This is the project's last personal login that can manage it, so removing it would lock everyone out. Give another personal login manage first, then try again.", 409)
}

func (a *api) revoke(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("credential_id")
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "credentials.revoke", Target: id, Key: k, Request: struct{}{}}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		var revoked, read, write, manage int
		err := tx.QueryRowContext(ctx, "SELECT c.revoked,g.can_read,g.can_write,g.can_manage FROM credentials c JOIN grants g ON g.credential_id=c.id WHERE c.id=? AND g.project_id=? AND c.is_admin=0", id, scope.ProjectID).Scan(&revoked, &read, &write, &manage)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, core.Fail("not_found", "The credential is unavailable in this project.", 404)
		}
		if err != nil {
			return nil, err
		}
		if revoked == 0 && (read != 0 || write != 0 || manage != 0) {
			if manage != 0 {
				if err = keepsManager(ctx, tx, scope.ProjectID, id); err != nil {
					return nil, err
				}
			}
			// This URL revokes only its project's authority. A credential may
			// retain a grant elsewhere; never revoke another project's access.
			if _, err = tx.ExecContext(ctx, "UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id=? AND project_id=?", id, scope.ProjectID); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE credentials SET revoked=1 WHERE id=? AND NOT EXISTS(SELECT 1 FROM grants WHERE credential_id=? AND (can_read=1 OR can_write=1 OR can_manage=1))", id, id); err != nil {
				return nil, err
			}
			if err = core.RetireLostConnectorEventSubscriptions(ctx, tx, id, scope.ProjectID); err != nil {
				return nil, err
			}
			if err = core.AppendEvent(ctx, tx, scope, "credentials.revoked", id, 1, map[string]string{"id": id}); err != nil {
				return nil, err
			}
		}
		return map[string]string{"id": id, "project_id": scope.ProjectID, "outcome": "revoked"}, nil
	})
	complete(w, result, err)
}

// replaceConnectorWorkers changes which workers an existing connector
// credential may act as in this project, for hand-made (static) connector
// tokens that Connected apps cannot list. It needs project management, keeps
// the token, principal and permissions, and is guarded by the current worker
// list. "*" in expected_worker_ids/worker_ids is all workers, including new
// ones, and stands alone.
func (a *api) replaceConnectorWorkers(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var wire struct {
		ExpectedWorkerIDs []string `json:"expected_worker_ids"`
		WorkerIDs         []string `json:"worker_ids"`
	}
	if err = core.ReadJSON(w, r, &wire); err != nil {
		core.WriteError(w, err)
		return
	}
	normalize := func(ids []string) ([]string, bool) {
		if len(ids) == 0 || len(ids) > core.MaxConnectorWorkers {
			return nil, false
		}
		out := slices.Clone(ids)
		slices.Sort(out)
		if len(slices.Compact(slices.Clone(out))) != len(out) {
			return nil, false
		}
		for _, id := range out {
			if !boundedText(id, 128) || id == core.AllWorkers && len(out) != 1 {
				return nil, false
			}
		}
		return out, true
	}
	expected, okExpected := normalize(wire.ExpectedWorkerIDs)
	workers, okWorkers := normalize(wire.WorkerIDs)
	if !okExpected || !okWorkers {
		core.WriteError(w, core.Fail("validation_failed", "Provide expected_worker_ids and worker_ids: one to sixteen distinct workers, or [\"*\"] for all workers.", 400))
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("credential_id")
	input := struct {
		ExpectedWorkerIDs []string `json:"expected_worker_ids"`
		WorkerIDs         []string `json:"worker_ids"`
	}{expected, workers}
	value, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "credentials.connector_workers.replace", Target: id, Key: k, Request: input}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		const staticWorkerRows = `SELECT b.worker_id FROM connector_credentials b JOIN credentials c ON c.id=b.credential_id
			JOIN grants g ON g.credential_id=b.credential_id AND g.project_id=b.project_id
			WHERE b.credential_id=? AND b.project_id=? AND c.is_admin=0 AND c.revoked=0 AND g.can_read=1
			AND NOT EXISTS (SELECT 1 FROM oauth_grants o WHERE o.credential_id=b.credential_id)`
		rows, err := tx.QueryContext(ctx, staticWorkerRows+` ORDER BY b.worker_id`, id, scope.ProjectID)
		if err != nil {
			return nil, err
		}
		var current []string
		for rows.Next() {
			var worker string
			if err = rows.Scan(&worker); err != nil {
				rows.Close()
				return nil, err
			}
			current = append(current, worker)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if len(current) == 0 {
			return nil, core.Fail("not_found", "No active connector credential with that ID acts in this project.", 404)
		}
		if !slices.Equal(current, expected) {
			return nil, &core.Error{Code: "connector_workers_changed", Message: "The connector's workers changed; compare the returned current_worker_ids with the intended change before retrying.", Status: 409, Details: map[string]any{"credential_id": id, "current_worker_ids": current}}
		}
		outcome := "unchanged"
		if !slices.Equal(current, workers) {
			if _, err = tx.ExecContext(ctx, `DELETE FROM connector_credentials WHERE credential_id=? AND project_id=?`, id, scope.ProjectID); err != nil {
				return nil, err
			}
			for _, worker := range workers {
				if err = core.BindConnectorCredential(ctx, tx, id, scope.ProjectID, worker); err != nil {
					return nil, err
				}
			}
			if err = core.RetireLostConnectorEventSubscriptions(ctx, tx, id, scope.ProjectID); err != nil {
				return nil, err
			}
			if err = core.AppendEvent(ctx, tx, scope, "credentials.connector_workers_changed", id, 1, map[string]any{"id": id, "previous_workers": current, "workers": workers}); err != nil {
				return nil, err
			}
			outcome = "updated"
		}
		return map[string]any{"id": id, "project_id": scope.ProjectID, "outcome": outcome, "worker_ids": workers}, nil
	})
	complete(w, value, err)
}
