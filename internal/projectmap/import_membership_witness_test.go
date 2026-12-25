package projectmap

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestImportMembershipAloneWitnessesExactRevisionBoundaries(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range []string{
		ImportSourceProofSchemaSQL(), ImportApprovalHistorySchemaSQL(), ImportApprovalRevisionIndexSchemaSQL(),
		ImportApprovalSchemaSQL(), ImportLatestApprovalSourceRevisionIndexSchemaSQL(),
		ImportFirstCaptureSchemaSQL(), ImportFirstCaptureSourceRevisionIndexSchemaSQL(),
		ImportInitialCaptureSchemaSQL(), ImportInitialCaptureSourceRevisionIndexSchemaSQL(),
		mapImportItemsVersionTwoDDL, ImportItemSourceRevisionIndexSchemaSQL(),
		ImportMembershipSchemaSQL(), ImportMembershipSourceRevisionIndexSchemaSQL(),
		ImportLatestOccurrenceSchemaSQL(), ImportLatestOccurrenceSourceRevisionIndexSchemaSQL(),
	} {
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	// This deliberately incomplete stored state is not reachable through a
	// successful import: only the immutable first membership survived.
	if _, err := db.ExecContext(ctx, `INSERT INTO project_map_import_membership
		VALUES('p','source','item','entry',3),('other','source','item','entry',50)`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		source, project string
		revision        int64
		boundary, want  bool
	}{
		{"source", "p", 2, false, true}, {"source", "p", 3, true, true},
		{"source", "p", 3, false, false}, {"source", "p", 4, true, false},
		{"unrelated", "p", 2, false, false}, {"source", "outside", 2, false, false},
	} {
		got, err := importRevisionWitnesses(ctx, db, c.project, c.source, c.revision, c.boundary)
		if err != nil || got != (importRevisionEvidence{membership: c.want}) || got.any() != c.want {
			t.Fatalf("membership-only boundary %+v: %+v / %v", c, got, err)
		}
	}
	checkPlan := func(query string) {
		t.Helper()
		rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, "p", "source", 2)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		found := false
		for rows.Next() {
			var id, parent, unused int
			var plan string
			if err := rows.Scan(&id, &parent, &unused, &plan); err != nil {
				t.Fatal(err)
			}
			found = found || strings.Contains(plan, "SEARCH project_map_import_membership USING COVERING INDEX project_map_import_membership_source_revision (project_id=? AND source_key=? AND source_revision>?)")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatal("membership lookup did not perform a covering project/source/revision range seek")
		}
	}
	for _, query := range []string{importWitnessAfterSQL, importWitnessAtOrAfterSQL} {
		checkPlan(query)
	}
}

func TestImportMembershipIndexRefusesMissingOrConflictingDefinition(t *testing.T) {
	for _, declaration := range []string{
		"",
		"CREATE INDEX project_map_import_membership_source_revision ON project_map_import_membership(item_key)",
	} {
		store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "data"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		if err := jobs.EnsureSchema(t.Context(), store); err != nil {
			t.Fatal(err)
		}
		if err := EnsureSchema(t.Context(), store); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec("DROP INDEX project_map_import_membership_source_revision; " + declaration); err != nil {
			t.Fatal(err)
		}
		var failure *core.Error
		if err := EnsureSchema(t.Context(), store); !errors.As(err, &failure) || failure.Code != "schema_invalid" {
			t.Fatalf("startup accepted an incompatible membership index: %v", err)
		}
		var count int
		var stored string
		if err := store.DB().QueryRow(`SELECT count(*),coalesce(max(sql),'') FROM sqlite_schema WHERE name='project_map_import_membership_source_revision' COLLATE NOCASE`).Scan(&count, &stored); err != nil {
			t.Fatal(err)
		}
		if declaration == "" && count != 0 || declaration != "" && (count != 1 || stored != declaration) {
			t.Fatalf("startup changed the index: count=%d, declaration=%q", count, stored)
		}
	}
}
