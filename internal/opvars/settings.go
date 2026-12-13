package opvars

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func registerSettings(mux apiroutes.Registrar, store *core.Store) {
	root := "/api/v1/projects/{project_id}/settings"
	base := root + "/{key}"
	apiroutes.Client(mux).HandleFunc("GET "+root, listSettingsHandler(store))
	apiroutes.Client(mux).HandleFunc("GET "+base+"/history", history(store, true))
	apiroutes.Client(mux).HandleFunc("GET "+base, readSettingHandler(store))
	apiroutes.Private(mux).HandleFunc("PUT "+base, setSettingHandler(store))
}

func validStoredKey(key string) bool {
	_, setting := settingsmodel.StoredDescriptor(key)
	return setting || opvarsmodel.ValidKey(key)
}

func settingCollision(ctx context.Context, tx *sql.Tx, project, key string) error {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM operator_variable_history
 WHERE project_id IN ('',?) AND key=?)`, project, key).Scan(&exists)
	if err == nil && exists {
		return core.Fail("setting_key_collision", "A legacy operator variable uses this reserved setting key. An operator must resolve the collision before this setting can take effect.", 409)
	}
	return err
}

// ReadSetting resolves the typed setting in the caller's database snapshot.
func ReadSetting(ctx context.Context, tx *sql.Tx, project, key string) (settingsmodel.Detail, error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok {
		return settingsmodel.Detail{}, core.Fail("unknown_setting", "No setting is registered for this key.", 400)
	}
	if desc.WorkerID != "" {
		if err := core.CheckActiveWorker(ctx, tx, project, desc.WorkerID); err != nil {
			return settingsmodel.Detail{}, err
		}
	}
	if err := settingCollision(ctx, tx, project, key); err != nil {
		return settingsmodel.Detail{}, err
	}
	stored := desc.StorageKey()
	instance, overrides, err := current(ctx, tx, project, stored, false)
	if err != nil {
		return settingsmodel.Detail{}, err
	}
	i, p := instance[stored], overrides[stored]
	if i.Revision > 0 && (!desc.ValidScope(opvarsmodel.ScopeInstance) || i.Set && !desc.ValidValue(i.Value)) ||
		p.Revision > 0 && (!desc.ValidScope(opvarsmodel.ScopeProject) || p.Set && !desc.ValidValue(p.Value)) {
		return settingsmodel.Detail{}, unavailable()
	}
	out := settingsmodel.Detail{
		Descriptor: desc, Value: desc.Default, Scope: "default",
		Instance: settingsmodel.ScopeValue{Value: i.Value, Revision: i.Revision},
		Project:  settingsmodel.ScopeValue{Value: p.Value, Revision: p.Revision},
	}
	switch {
	case i.Set && i.Value == desc.InstanceVetoValue:
		out.Scope, out.Value, out.Vetoed = opvarsmodel.ScopeInstance, i.Value, p.Set && p.Value != i.Value
	case p.Set:
		out.Scope, out.Value = opvarsmodel.ScopeProject, p.Value
	case i.Set:
		out.Scope, out.Value = opvarsmodel.ScopeInstance, i.Value
	}
	return out, nil
}

func listSettingsHandler(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := readScope(store, w, r); ok {
			respond(w, settingsmodel.Catalog{Settings: settingsmodel.ReviewSettings()}, nil)
		}
	}
}

func readSettingHandler(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, _, ok := readScope(store, w, r)
		if !ok {
			return
		}
		var out settingsmodel.Detail
		err := store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			out, err = ReadSetting(ctx, tx, scope.ProjectID, r.PathValue("key"))
			return err
		})
		respond(w, out, err)
	}
}

func setSettingHandler(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query")
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		key := r.PathValue("key")
		desc, ok := settingsmodel.Lookup(key)
		if !ok {
			core.WriteError(w, core.Fail("unknown_setting", "No setting is registered for this key.", 400))
			return
		}
		var body writeBody
		if err = core.ReadJSONLimit(w, r, &body, 4<<10); err != nil {
			core.WriteError(w, err)
			return
		}
		var value *string
		if len(body.Value) == 0 || json.Unmarshal(body.Value, &value) != nil {
			core.WriteError(w, core.Fail("validation_failed", "Supply a setting value or explicit null to reset it.", 400))
			return
		}
		if !desc.ValidScope(body.Scope) || value != nil && !desc.ValidValue(*value) || body.ExpectedRevision == nil || *body.ExpectedRevision < 0 || *body.ExpectedRevision == math.MaxInt64 {
			core.WriteError(w, core.Fail("validation_failed", "Use a supported value and scope and supply the current scope revision (0 if unset).", 400))
			return
		}
		idempotency, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if body.Scope == opvarsmodel.ScopeInstance {
			scope, err = apiroutes.PinInstanceAdmin(r, scope, permissions.InstanceSetting)
			if err != nil {
				core.WriteError(w, err)
				return
			}
		}
		target := storageProject(body.Scope, scope.ProjectID)
		req := writeRequest{key, body.Scope, value, body.ExpectedRevision}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "operator.setting.set", Target: body.Scope + ":" + key, Key: idempotency, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if desc.WorkerID != "" {
				if err := core.CheckActiveWorker(ctx, tx, target, desc.WorkerID); err != nil {
					return nil, err
				}
			}
			if err := settingCollision(ctx, tx, target, key); err != nil {
				return nil, err
			}
			return writeValue(ctx, tx, target, desc.StorageKey(), scope.PrincipalID, req)
		})
		respond(w, json.RawMessage(result), err)
	}
}
