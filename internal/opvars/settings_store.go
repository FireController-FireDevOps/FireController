package opvars

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Store keeps the settings of one revisioned record outside the variable
// history. Running review work pins such records by revision, so the
// registry reads and writes them where they live; there is no second copy.
type Store struct {
	Name string
	// Read returns the key's stored value, whether it is set, and the
	// record's revision (0 when the record does not exist).
	Read func(ctx context.Context, tx *sql.Tx, project, key string) (value string, set bool, revision int64, err error)
	// Write applies one key under the record's exact revision. A nil value
	// resets the key. It returns the record's new revision.
	Write func(ctx context.Context, tx *sql.Tx, scope core.Scope, key string, value *string, expected int64) (int64, error)
	// After runs once a write commits.
	After func()
	// Notice, when set, explains a stored value that is not taking effect.
	Notice func(ctx context.Context, tx *sql.Tx, project, key string) (string, error)
	// Reassert writes even an unchanged value: setting an automatic review
	// channel on again rearms it and records the new authorizer.
	Reassert bool
}

type stores map[string]Store

func byName(settingStores []Store) stores {
	kept := make(stores, len(settingStores))
	for _, s := range settingStores {
		kept[s.Name] = s
	}
	return kept
}

// ProjectSettings reads and changes a project's own settings inside a
// caller's transaction, for features that save several at once.
type ProjectSettings struct {
	store *core.Store
	kept  stores
}

func NewProjectSettings(store *core.Store, settingStores ...Store) ProjectSettings {
	return ProjectSettings{store, byName(settingStores)}
}

// Value is the project's value of a setting. Where an instance-wide stop wins
// for now, it is still the project's own choice.
func (p ProjectSettings) Value(ctx context.Context, tx *sql.Tx, project, key string) (string, error) {
	detail, err := p.read(ctx, tx, project, key)
	if detail.Vetoed {
		return detail.Project.Value, err
	}
	return detail.Value, err
}

func (p ProjectSettings) read(ctx context.Context, tx *sql.Tx, project, key string) (settingsmodel.Detail, error) {
	if desc, ok := settingsmodel.Lookup(key); ok && desc.Store != "" {
		return p.kept.read(ctx, tx, project, desc)
	}
	return ReadSetting(ctx, tx, project, key)
}

// Set changes one project setting at its current revision. The default clears
// the project's value, unless an instance value would then show through.
func (p ProjectSettings) Set(ctx context.Context, tx *sql.Tx, scope core.Scope, key, value string) error {
	detail, err := p.read(ctx, tx, scope.ProjectID, key)
	if err != nil {
		return err
	}
	req := writeRequest{Key: key, Scope: opvarsmodel.ScopeProject, Value: &value, ExpectedRevision: &detail.Project.Revision}
	if value == detail.Descriptor.Default && detail.Instance.Value == "" {
		req.Value = nil
	} else if !detail.Descriptor.ValidValue(value) {
		return core.Fail("validation_failed", "Use a supported value for "+key+".", 400)
	}
	_, err = p.kept.apply(ctx, tx, p.store, scope, detail.Descriptor, req)
	return err
}

// Saved runs the follow-up of every store the committed keys belong to.
func (p ProjectSettings) Saved(keys []string) {
	done := map[string]bool{}
	for _, key := range keys {
		desc, _ := settingsmodel.Lookup(key)
		if after := p.kept[desc.Store].After; after != nil && !done[desc.Store] {
			done[desc.Store] = true
			after()
		}
	}
}

func (s stores) lookup(desc settingsmodel.Descriptor) (Store, error) {
	store, ok := s[desc.Store]
	if !ok {
		return Store{}, core.Fail("setting_unavailable", "This setting's store is not running on this server.", 503)
	}
	return store, nil
}

func (s stores) read(ctx context.Context, tx *sql.Tx, project string, desc settingsmodel.Descriptor) (settingsmodel.Detail, error) {
	store, err := s.lookup(desc)
	if err != nil {
		return settingsmodel.Detail{}, err
	}
	value, set, revision, err := store.Read(ctx, tx, project, desc.Key)
	if err != nil {
		return settingsmodel.Detail{}, err
	}
	out := settingsmodel.Detail{Descriptor: desc, Value: desc.Default, Scope: "default"}
	scope := opvarsmodel.ScopeProject
	if desc.ValidScope(opvarsmodel.ScopeInstance) {
		scope = opvarsmodel.ScopeInstance
	}
	stored := settingsmodel.ScopeValue{Revision: revision}
	if set {
		out.Value, out.Scope, stored.Value = value, scope, value
	}
	if scope == opvarsmodel.ScopeInstance {
		out.Instance = stored
	} else {
		out.Project = stored
	}
	if store.Notice != nil && project != "" {
		if out.Notice, err = store.Notice(ctx, tx, project, desc.Key); err != nil {
			return settingsmodel.Detail{}, err
		}
	}
	return out, nil
}

func (s stores) write(ctx context.Context, tx *sql.Tx, scope core.Scope, desc settingsmodel.Descriptor, req writeRequest) (Receipt, error) {
	store, err := s.lookup(desc)
	if err != nil {
		return Receipt{}, err
	}
	current, set, revision, err := store.Read(ctx, tx, scope.ProjectID, desc.Key)
	if err != nil {
		return Receipt{}, err
	}
	if *req.ExpectedRevision != revision {
		return Receipt{}, &core.Error{Code: "setting_revision_conflict", Message: "Reload the setting before replacing it.", Status: 409, Details: map[string]int64{"current_revision": revision}}
	}
	if !store.Reassert && (req.Value == nil && !set || req.Value != nil && set && current == *req.Value) {
		return Receipt{req.Key, req.Scope, revision, "unchanged"}, nil
	}
	next, err := store.Write(ctx, tx, scope, desc.Key, req.Value, revision)
	if err != nil {
		return Receipt{}, err
	}
	return Receipt{req.Key, req.Scope, next, "updated"}, nil
}
