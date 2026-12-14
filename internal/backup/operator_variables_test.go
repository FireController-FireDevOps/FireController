package backup

import (
	"database/sql"
	"net/http"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
)

func operatorVariableRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := newRestoreFixture(t)
	seedOperatorVariableRestore(t, f)
	return f
}

func seedOperatorVariableRestore(t *testing.T, f *restoreFixture) {
	t.Helper()
	if err := opvars.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	opvars.Register(f.handler.(*http.ServeMux), f.store)
	base := "/api/v1/projects/" + f.project + "/vars/provider_mode"
	f.request(t, "PUT", base, map[string]any{"scope": "instance", "value": "both"})
	f.request(t, "PUT", base, map[string]any{"scope": "instance", "value": "codex-low"})
	f.request(t, "PUT", base, map[string]any{"scope": "project", "value": "claude-low"})
	f.request(t, "PUT", base, map[string]any{"scope": "project", "value": nil})
}

func TestOperatorVariableCurrentHistoryValidatesWithoutWrites(t *testing.T) {
	f := operatorVariableRestoreFixture(t)
	ctx := t.Context()
	before := backupRows(t, f.store.DB())
	tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := validateSchema(ctx, tx, false); err != nil {
		t.Fatal("current source catalog refused", err)
	}
	if err := opvars.ValidateSnapshot(ctx, tx); err != nil {
		t.Fatal("ordinary operator-variable history refused", err)
	}
	var count int
	query := `SELECT count(*) FROM operator_variable_history WHERE key='provider_mode'`
	if err := tx.QueryRowContext(ctx, query).Scan(&count); err != nil || count != 4 {
		t.Fatal("fixture lacks all four retained revisions", count, err)
	}
	query = `SELECT value,revision FROM operator_variable_history WHERE project_id=? AND key='provider_mode' ORDER BY revision DESC LIMIT 1`
	for _, want := range []struct {
		scope string
		value sql.NullString
	}{{"", sql.NullString{String: "codex-low", Valid: true}}, {f.project, sql.NullString{}}} {
		var value sql.NullString
		var rev int64
		if err := tx.QueryRowContext(ctx, query, want.scope).Scan(&value, &rev); err != nil || value != want.value || rev != 2 {
			t.Fatal("current variable history lost its scope or revision", value, rev, err)
		}
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) {
		t.Fatal("history validation changed the current fixture")
	}
}

func TestOperatorVariableBundleRejectsCorruption(t *testing.T) {
	for _, change := range []string{
		`DELETE FROM operator_variable_history WHERE project_id='' AND revision=1`,
		`UPDATE operator_variable_history SET key='Upper' WHERE project_id=''`,
	} {
		t.Run(change, func(t *testing.T) {
			f := operatorVariableRestoreFixture(t)
			bundle := restoreBundle(t, f)
			mutateBundleSQL(t, bundle.Path, change)
			_, err := Inspect(t.Context(), bundle.Path)
			backupCode(t, err, "backup_invalid")
		})
	}
}
