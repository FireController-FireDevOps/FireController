package coordimport

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

type recordingMappingBudgetReader struct {
	SnapshotReader
	groupChecks int
}

func (r *recordingMappingBudgetReader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "GROUP BY") {
		r.groupChecks++
	}
	return r.SnapshotReader.QueryRowContext(ctx, query, args...)
}

func TestSnapshotMessageMappingBudgetChecksStoredProjectBytesBeforeGrouping(t *testing.T) {
	for _, tc := range []struct {
		name, project string
		wantRefusal   bool
	}{
		{"ASCII below limit", strings.Repeat("a", 127), false},
		{"ASCII at limit", strings.Repeat("a", 128), false},
		{"UTF-8 at limit", strings.Repeat("é", 64), false},
		{"UTF-8 one byte over", strings.Repeat("é", 64) + "x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := messageMappingBudgetFixture(t)
			if _, err := db.ExecContext(t.Context(), "INSERT INTO coordination_import_messages VALUES(?,?)", tc.project, 1); err != nil {
				t.Fatal(err)
			}
			reader := &recordingMappingBudgetReader{SnapshotReader: db}
			err := validateMessageMappingBudget(t.Context(), reader)
			wantGroups := 1
			if tc.wantRefusal {
				wantGroups = 0
			}
			if (err != nil) != tc.wantRefusal || reader.groupChecks != wantGroups {
				t.Fatalf("stored byte count %d: err=%v, group checks=%d, want %d", len(tc.project), err, reader.groupChecks, wantGroups)
			}
		})
	}
}

func TestSnapshotMessageMappingBudgetKeepsBinaryRevisionCardinality(t *testing.T) {
	db := messageMappingBudgetFixture(t)
	add := func(project string, revision int64) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), "INSERT INTO coordination_import_messages VALUES(?,?)", project, revision); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 100; i++ {
		add("Project", 1)
	}
	add("project", 1)
	add("Project", 2)
	if err := validateMessageMappingBudget(t.Context(), db); err != nil {
		t.Fatalf("distinct binary keys or revisions combined: %v", err)
	}
	add("Project", 1)
	if err := validateMessageMappingBudget(t.Context(), db); err == nil {
		t.Fatal("101 mappings in one exact project revision were accepted")
	}
}

func messageMappingBudgetFixture(t *testing.T) *sql.DB {
	return messageMappingEncodedFixture(t, "UTF-8")
}

func TestSnapshotMessageMappingBudgetAllowsStoredUTF16(t *testing.T) {
	for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
		db := messageMappingEncodedFixture(t, encoding)
		if _, err := db.ExecContext(t.Context(), "INSERT INTO coordination_import_messages VALUES (?,?)", strings.Repeat("x", 128), 1); err != nil {
			t.Fatal(err)
		}
		if err := validateMessageMappingBudget(t.Context(), db); err != nil {
			t.Fatalf("%s boundary refused: %v", encoding, err)
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO coordination_import_messages VALUES (?,?)", strings.Repeat("x", 129), 2); err != nil {
			t.Fatal(err)
		}
		if err := validateMessageMappingBudget(t.Context(), db); err == nil {
			t.Fatalf("%s oversized key accepted", encoding)
		}
	}
}
func messageMappingEncodedFixture(t *testing.T, encoding string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), "PRAGMA encoding='"+encoding+"'"); err != nil {
		t.Fatal(err)
	}
	// Only the grouping columns are needed; the declared NOCASE column makes
	// the existing explicit BINARY grouping contract observable in this fixture.
	if _, err := db.ExecContext(t.Context(), `CREATE TABLE coordination_import_messages (
		project_id TEXT NOT NULL COLLATE NOCASE, import_revision INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return db
}
