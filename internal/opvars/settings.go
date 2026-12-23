package opvars

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func registerSettings(mux apiroutes.Registrar, store *core.Store, kept stores) {
	root := "/api/v1/projects/{project_id}/settings"
	base := root + "/{key}"
	apiroutes.Client(mux).HandleFunc("GET "+root, listSettingsHandler(store))
	apiroutes.Client(mux).HandleFunc("GET "+base+"/history", history(store, true))
	apiroutes.Client(mux).HandleFunc("GET "+base, readSettingHandler(store, kept))
	apiroutes.Private(mux).HandleFunc("PUT "+base, setSettingHandler(store, kept))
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
	if desc.Store != "" {
		return settingsmodel.Detail{}, core.Fail("setting_unavailable", "This setting is kept in its own record; read it through the settings API.", 409)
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
			respond(w, settingsmodel.Catalog{Settings: settingsmodel.Settings()}, nil)
		}
	}
}

func readSettingHandler(store *core.Store, kept stores) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, _, ok := readScope(store, w, r)
		if !ok {
			return
		}
		var out settingsmodel.Detail
		err := store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			key := r.PathValue("key")
			if desc, ok := settingsmodel.Lookup(key); ok && desc.Store != "" {
				var err error
				out, err = kept.read(ctx, tx, scope.ProjectID, desc)
				return err
			}
			var err error
			out, err = ReadSetting(ctx, tx, scope.ProjectID, key)
			return err
		})
		respond(w, out, err)
	}
}

func setSettingHandler(store *core.Store, kept stores) http.HandlerFunc {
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
		// Quiet time is one person's switch: whoever manages the operations home
		// may press it from the website, where nobody is an instance administrator.
		person := key == settingsmodel.QuietUntil && scope.BrowserSession()
		if body.Scope == opvarsmodel.ScopeInstance && !person {
			scope, err = apiroutes.PinInstanceAdmin(r, scope, permissions.InstanceSetting)
			if err != nil {
				core.WriteError(w, err)
				return
			}
		}
		req := writeRequest{key, body.Scope, value, body.ExpectedRevision}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "operator.setting.set", Target: body.Scope + ":" + key, Key: idempotency, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if person {
				if err := authorizeQuiet(ctx, tx, scope); err != nil {
					return nil, err
				}
			}
			return kept.apply(ctx, tx, store, scope, desc, req)
		})
		if err == nil && desc.Store != "" && kept[desc.Store].After != nil {
			kept[desc.Store].After()
		}
		respond(w, json.RawMessage(result), err)
	}
}

// apply writes one setting under its own authority and revision rules.
func (s stores) apply(ctx context.Context, tx *sql.Tx, store *core.Store, scope core.Scope, desc settingsmodel.Descriptor, req writeRequest) (Receipt, error) {
	if desc.WriteAuthority[req.Scope] == "project_admin" {
		if err := store.AuthorizeProjectManager(ctx, tx, scope); err != nil {
			return Receipt{}, err
		}
	}
	if desc.Store != "" {
		return s.write(ctx, tx, scope, desc, req)
	}
	target := storageProject(req.Scope, scope.ProjectID)
	if desc.WorkerID != "" {
		if err := core.CheckActiveWorker(ctx, tx, target, desc.WorkerID); err != nil {
			return Receipt{}, err
		}
	}
	if err := settingCollision(ctx, tx, target, desc.Key); err != nil {
		return Receipt{}, err
	}
	if desc.Key == settingsmodel.QuietUntil {
		value, err := quietValue(ctx, tx, req.Value, time.Now())
		if err != nil {
			return Receipt{}, err
		}
		req.Value = value
	}
	return writeValue(ctx, tx, target, desc.StorageKey(), scope.PrincipalID, req)
}

// IntSetting resolves an integer setting in the caller's snapshot. When the
// stored value cannot be read it returns the built-in default with the error,
// so timing settings keep working while the fault is reported.
func IntSetting(ctx context.Context, tx *sql.Tx, project, key string) (int, error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok || desc.Type != "integer" {
		return 0, core.Fail("unknown_setting", "No integer setting is registered for this key.", 400)
	}
	fallback, _ := strconv.Atoi(desc.Default)
	detail, err := ReadSetting(ctx, tx, project, key)
	if err != nil {
		return fallback, err
	}
	value, err := strconv.Atoi(detail.Value)
	if err != nil {
		return fallback, err
	}
	return value, nil
}

// Held reports whether an on/hold setting is held. An unreadable or colliding
// value counts as held, so a broken store never releases provider writes.
func Held(ctx context.Context, tx *sql.Tx, project, key string) bool {
	detail, err := ReadSetting(ctx, tx, project, key)
	return err != nil || detail.Value == settingsmodel.Hold
}

// On reports whether an off/on setting is on. An unreadable value counts as off.
func On(ctx context.Context, store *core.Store, project, key string) bool {
	on := false
	_ = store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		detail, err := ReadSetting(ctx, tx, project, key)
		on = err == nil && detail.Value == settingsmodel.On
		return err
	})
	return on
}

// ReadInt resolves an integer setting in its own read snapshot, for loops that
// hold no transaction. Errors are logged and the default is used.
func ReadInt(ctx context.Context, store *core.Store, project, key string) int {
	var value int
	err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		value, err = IntSetting(ctx, tx, project, key)
		return err
	})
	if err != nil {
		slog.WarnContext(ctx, "setting unavailable; using default", "key", key, "reason", err.Error())
	}
	return value
}
