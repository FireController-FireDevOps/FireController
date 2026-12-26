package core

import (
	"path/filepath"
	"testing"
)

func TestWatchedBranchRosterCountsOnlyActiveLists(t *testing.T) {
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<101) INSERT INTO projects(id,name,github_repository_id,repository) SELECT 'fixture-'||i,'Fixture '||i,i,'example/r'||i FROM n`,
		`INSERT INTO project_watched_branches SELECT id,'["main"]',1,'fixture','2026-12-19T12:00:00Z' FROM projects WHERE id LIKE 'fixture-%'`,
	} {
		if _, err := s.writer.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := WatchedBranchRoster(t.Context(), s.DB()); err == nil {
		t.Fatal("101 watches exceeded the bound")
	}
	if _, err := s.writer.ExecContext(t.Context(), `UPDATE project_watched_branches SET branches_json='[]',revision=2 WHERE project_id='fixture-1'`); err != nil {
		t.Fatal(err)
	}
	got, bad, err := WatchedBranchRoster(t.Context(), s.DB())
	if err != nil || len(got) != 100 || len(bad) != 0 {
		t.Fatalf("cleared list consumed a slot: %d watches, %d unreadable, %v", len(got), len(bad), err)
	}
}
