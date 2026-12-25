package backup

import (
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

func TestDraftProbeIndexBackupRejectsMissingOrChangedSchema(t *testing.T) {
	for _, mutation := range []string{
		`DROP INDEX review_operations_draft_probe`,
		`DROP INDEX review_operations_draft_probe; CREATE INDEX review_operations_draft_probe ON review_operations(id) WHERE state='queued' AND channel='hosted' AND reason='cli_draft_wait'`,
		`UPDATE metadata SET value='5' WHERE key='schema:review_execution_indexes'`,
		`UPDATE metadata SET value='1' WHERE key='schema:review_execution_indexes'`,
		`UPDATE metadata SET value='2' WHERE key='schema:review_execution_indexes'`,
		`UPDATE metadata SET value='3' WHERE key='schema:review_execution_indexes'`,
	} {
		t.Run(mutation, func(t *testing.T) {
			store, _ := historyInventoryFixture(t)
			if err := reviewexec.EnsureSchema(t.Context(), store); err != nil {
				t.Fatal(err)
			}
			if _, err := validateSchema(t.Context(), store.DB(), false); err != nil {
				t.Fatal("canonical draft-probe baseline", err)
			}
			indexDDL := func() string {
				t.Helper()
				var ddl string
				if err := store.DB().QueryRow(`SELECT COALESCE((SELECT sql FROM sqlite_schema WHERE type='index' AND name='review_operations_draft_probe'),'')`).Scan(&ddl); err != nil {
					t.Fatal(err)
				}
				return ddl
			}
			canonical := indexDDL()
			if canonical == "" {
				t.Fatal("draft-probe index missing from baseline")
			}
			if _, err := store.DB().Exec(mutation); err != nil {
				t.Fatal(err)
			}
			if changed := indexDDL() != canonical; changed != strings.HasPrefix(mutation, "DROP INDEX") {
				t.Fatal("draft-probe fixture did not apply the intended change")
			}
			before := backupRows(t, store.DB())
			_, err := validateSchema(t.Context(), store.DB(), false)
			backupCode(t, err, "backup_invalid")
			if !reflect.DeepEqual(before, backupRows(t, store.DB())) {
				t.Fatal("backup validation changed source")
			}
		})
	}
}
