package opvars_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestSnapshotSeparatesUnsetFromInvalidStoredVariable(t *testing.T) {
	f := setup(t)
	const key = "bound"
	const at = "2026-12-03T00:00:00Z"
	const actor = "ordinary-operator"
	ctx := t.Context()
	for i, value := range []any{strings.Repeat("雪", 80), nil} {
		if _, err := f.store.DB().ExecContext(ctx, `INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES(?,?,?,?,?,?)`, f.project, key, i+1, value, actor, at); err != nil {
			t.Fatal(err)
		}
	}
	check := func() error {
		t.Helper()
		tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return opvars.ValidateSnapshot(ctx, tx)
	}
	if err := check(); err != nil {
		t.Fatal("valid TEXT value and explicit unset must survive", err)
	}
	for _, value := range []any{strings.Repeat("雪", 80) + "x", []byte("stored as blob")} {
		if _, err := f.store.DB().ExecContext(ctx, `UPDATE operator_variable_history SET value=? WHERE project_id=? AND key=? AND revision=2`, value, f.project, key); err != nil {
			t.Fatal(err)
		}
		var fail *core.Error
		if err := check(); !errors.As(err, &fail) || fail.Code != "storage_unavailable" {
			t.Fatalf("damaged snapshot value was not refused: %v", err)
		}
	}
}

func TestSnapshotSeparatesTypedSettingsFromOpaqueCapacity(t *testing.T) {
	f := setup(t)
	desc, _ := settingsmodel.Lookup(settingsmodel.AutoRestack)
	for i := 0; i < 32; i++ {
		receipt(t, f.set(f.manager, f.project, fmt.Sprintf("opaque.%d", i), "project", "value", nil))
	}
	expect(t, f.call("PUT", "/api/v1/projects/"+f.project+"/settings/"+desc.Key, f.manager,
		map[string]any{"scope": "project", "value": "off", "expected_revision": 0}), 200)
	check := func() error {
		t.Helper()
		tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return opvars.ValidateSnapshot(t.Context(), tx)
	}
	if err := check(); err != nil {
		t.Fatal("typed setting consumed opaque capacity", err)
	}
	expect(t, f.call("PUT", "/api/v1/projects/"+f.project+"/settings/"+desc.Key, f.manager,
		map[string]any{"scope": "project", "value": nil, "expected_revision": 1}), 200)
	if err := check(); err != nil {
		t.Fatal("reset revision should survive backup validation", err)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE operator_variable_history SET value='bad' WHERE key=?`, desc.StorageKey()); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("snapshot accepted an invalid typed setting value")
	}
}
