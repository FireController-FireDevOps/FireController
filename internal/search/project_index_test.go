package search

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestProjectIndexRankingAndLifecycle(t *testing.T) {
	f := newFixture(t)
	exists := func(project string) bool {
		t.Helper()
		var found bool
		f.must(f.index.reader.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", projectWords(project)).Scan(&found))
		return found
	}
	if exists("project_one") || exists("project_two") {
		t.Fatal("empty project created FTS")
	}
	first := f.job("one", "alpha alpha alpha", "beta")
	second := f.job("one", "beta beta beta", "alpha")
	f.must(f.index.follow(t.Context()))
	if !exists("project_one") || exists("project_two") {
		t.Fatal("wrong lazy FTS creation")
	}
	const rest = "&kind=job&limit=1"
	before := f.search("one", "alpha beta", rest)
	if before.Counts.Job != 2 || !before.HasMore || len(before.Items) != 1 || (before.Items[0].ID != first && before.Items[0].ID != second) {
		t.Fatalf("unexpected initial rank %+v", before)
	}
	beforeNext := f.search("one", "alpha beta", rest+"&cursor="+url.QueryEscape(before.Cursor))
	for i := 0; i < 100; i++ {
		f.job("two", "beta beta beta", "foreign beta")
	}
	f.must(f.index.follow(t.Context()))
	if !exists("project_two") {
		t.Fatal("foreign table not created")
	}
	if got := f.search("one", "alpha beta", rest); !reflect.DeepEqual(got, before) {
		t.Fatalf("foreign corpus affected first page: %+v vs %+v", got, before)
	}
	if got := f.search("one", "alpha beta", rest+"&cursor="+url.QueryEscape(before.Cursor)); !reflect.DeepEqual(got, beforeNext) {
		t.Fatalf("foreign corpus affected cursor page: %+v vs %+v", got, beforeNext)
	}
	_, err := f.store.DB().Exec("INSERT INTO project_archives VALUES('project_two','2026-01-01T00:00:00Z','actor')")
	f.must(err)
	f.must(f.index.follow(t.Context()))
	if !exists("project_two") {
		t.Fatal("archive dropped FTS")
	}
	if got := f.search("two", "foreign", ""); got.Counts.Job != 100 {
		t.Fatalf("archive read behavior changed: %+v", got)
	}
	tx, err := f.store.DB().Begin()
	f.must(err)
	defer tx.Rollback()
	// This PR predecessor does not have the project deletion API. Simulate its
	// final authoritative row removal in this disposable fixture with normal
	// foreign-key enforcement, as opposed to removing only the index.
	for _, statement := range []string{
		"DELETE FROM job_assignment_provenance WHERE project_id=?",
		"DELETE FROM jobs WHERE project_id=?",
		"DELETE FROM project_archives WHERE project_id=?",
		"DELETE FROM events WHERE project_id=?",
		"DELETE FROM grants WHERE project_id=?",
		"DELETE FROM project_handles WHERE project_id=?",
		"DELETE FROM workers WHERE project_id=?",
		"DELETE FROM projects WHERE id=?",
	} {
		_, err = tx.Exec(statement, "project_two")
		f.must(err)
	}
	f.must(tx.Commit())
	f.must(f.index.follow(t.Context()))
	if exists("project_two") || !exists("project_one") {
		t.Fatal("wrong project table dropped")
	}
	for _, table := range []string{"docs", "sources", "project_indexes"} {
		var count int
		f.must(f.index.reader.QueryRow("SELECT count(*) FROM " + table + " WHERE project='project_two'").Scan(&count))
		if count != 0 {
			t.Fatalf("deleted project retained in %s", table)
		}
	}
	if got := f.search("one", "alpha beta", rest); !reflect.DeepEqual(got, before) {
		t.Fatalf("deletion affected surviving page: %+v", got)
	}
}

func TestProjectWordsIdentifier(t *testing.T) {
	got := projectWords("project_'; DROP TABLE docs; --")
	if len(got) != 70 || !strings.HasPrefix(got, "words_") || strings.Trim(got[6:], "0123456789abcdef") != "" || got == projectWords("other") {
		t.Fatalf("unsafe identifier %q", got)
	}
}
