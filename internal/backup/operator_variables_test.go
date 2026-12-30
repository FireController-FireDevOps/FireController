package backup

import (
	"database/sql"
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
	// Free-form variables are gone, but a backup may hold what they wrote.
	for _, row := range []struct {
		project  string
		revision int
		value    any
	}{{"", 1, "both"}, {"", 2, "codex-low"}, {f.project, 1, "claude-low"}, {f.project, 2, nil}} {
		if _, err := f.store.DB().Exec(`INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES(?,'provider_mode',?,?,'old-operator','2026-12-03T00:00:00Z')`, row.project, row.revision, row.value); err != nil {
			t.Fatal(err)
		}
	}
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
