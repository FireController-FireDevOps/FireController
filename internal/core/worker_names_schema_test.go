package core

import (
	"path/filepath"
	"strings"
	"testing"
)

const predecessorWorkerTable = `CREATE TABLE "workers"` + predecessorWorkerColumns

const predecessorWorkerColumns = `(project_id TEXT NOT NULL REFERENCES projects(id),id TEXT NOT NULL,name TEXT NOT NULL,PRIMARY KEY(project_id,id),UNIQUE(project_id,name))`

func TestWorkerSchemaV6RejectsUnexpectedWriteConstraintsOnStartup(t *testing.T) {
	for _, tc := range []struct{ name, statement string }{
		{"obsolete unique name index", "CREATE UNIQUE INDEX obsolete_worker_names ON workers(project_id,name)"},
		{"nonunique expression index", "CREATE INDEX worker_name_length ON workers(length(name))"},
		{"partial index", "CREATE INDEX worker_named_lookup ON workers(name) WHERE name<>''"},
		{"same-name altered display expression", "CREATE INDEX workers_project_display_name ON workers(project_id,upper(name),id)"},
		{"same-name partial display lookup", PresentationWorkerDisplayNameIndexSQL + " WHERE name<>''"},
		{"same-name plain display lookup", "CREATE INDEX workers_project_display_name ON workers(project_id,name,id)"},
		{"same-name unique display index", "CREATE UNIQUE INDEX workers_project_display_name ON workers(project_id,lower(name),id)"},
		{"unexpected worker trigger", "CREATE TRIGGER unexpected_worker_trigger AFTER INSERT ON WORKERS BEGIN SELECT 1; END"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			store, err := Open(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(tc.statement, "workers_project_display_name") {
				if _, err := store.DB().Exec(`DROP INDEX workers_project_display_name; DELETE FROM metadata WHERE key='schema:worker_display_order'`); err != nil {
					store.Close()
					t.Fatal(err)
				}
			}
			if _, err := store.DB().Exec(tc.statement); err != nil {
				store.Close()
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(t.Context(), dir)
			if reopened != nil {
				reopened.Close()
			}
			browserCoreCode(t, err, "schema_invalid")
		})
	}
}

func TestWorkerSchemaV6RetainsOrdinaryNonUniqueLookupIndex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`CREATE INDEX worker_id_lookup ON workers(id COLLATE BINARY); CREATE INDEX worker_name_nocase_lookup ON workers(name COLLATE NOCASE); CREATE INDEX worker_name_rtrim_lookup ON workers(name COLLATE RTRIM)`); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var retained int
	if err := reopened.DB().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name IN ('worker_id_lookup','worker_name_nocase_lookup','worker_name_rtrim_lookup')`).Scan(&retained); err != nil || retained != 3 {
		t.Fatalf("ordinary lookup indexes were not retained: %d %v", retained, err)
	}
}

func TestWorkerSchemaV6RetainsCanonicalPresentationLookupIndex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`DELETE FROM metadata WHERE key='schema:worker_display_order'; DROP INDEX workers_project_display_name`); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var ddl, stamp string
	if err := reopened.DB().QueryRow(`SELECT sql,(SELECT value FROM metadata WHERE key='schema:worker_display_order') FROM sqlite_schema WHERE name='workers_project_display_name'`).Scan(&ddl, &stamp); err != nil || ddl != PresentationWorkerDisplayNameIndexSQL || stamp != "1" {
		t.Fatalf("canonical presentation lookup index was not installed: ddl=%q stamp=%q err=%v", ddl, stamp, err)
	}
	if _, err := reopened.DB().Exec(`DROP INDEX workers_project_display_name`); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	stamped, err := Open(t.Context(), dir)
	if stamped != nil {
		stamped.Close()
	}
	browserCoreCode(t, err, "schema_invalid")
}

func TestWorkerSchemaV6RefusesMalformedStampedDisplayIndex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().ExecContext(t.Context(), `DROP INDEX workers_project_display_name;
		CREATE INDEX workers_project_display_name ON workers(project_id,upper(name),id)`); err != nil {
		t.Fatal(err)
	}
	var stamp string
	if err := store.DB().QueryRowContext(t.Context(), `SELECT value FROM metadata WHERE key='schema:worker_display_order'`).Scan(&stamp); err != nil || stamp != "1" {
		t.Fatalf("malformed index fixture must retain the installed stamp: %q %v", stamp, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), dir)
	if reopened != nil {
		reopened.Close()
	}
	browserCoreCode(t, err, "schema_invalid")
}

// Current Core installs and retains the canonical WorkerDisplayOrder domain
// without adopting older worker layouts or requiring Presentation to be installed.
func TestWorkerDisplayOrderFreshCurrentInstallSurvivesReopen(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	assertDisplayOrder := func(store *Store) {
		t.Helper()
		if err := ValidateWorkerDisplayOrderIndex(ctx, store.DB(), true); err != nil {
			t.Fatal(err)
		}
		var kind, stamp string
		var presentationInstalled bool
		if err := store.DB().QueryRowContext(ctx, `SELECT typeof(value),value,
			EXISTS(SELECT 1 FROM metadata WHERE key='schema:project_presentation')
			FROM metadata WHERE key='schema:worker_display_order'`).Scan(&kind, &stamp, &presentationInstalled); err != nil {
			t.Fatal(err)
		}
		if kind != "text" || stamp != "1" || presentationInstalled {
			t.Fatalf("unexpected display order/presentation stamps: %s %q; presentation=%v", kind, stamp, presentationInstalled)
		}
	}

	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	assertDisplayOrder(store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	assertDisplayOrder(reopened)
}
