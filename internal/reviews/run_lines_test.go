package reviews

import (
	"database/sql"
	"fmt"
	"testing"
)

func TestAttachRunLinesUsesTheRoundsOwnComparison(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	runs := []RunSummary{
		{Source: nativeSource, SourceRunID: "old", PullNumber: 7, Channel: "cli", HeadSHA: "h1"},
		{Source: nativeSource, SourceRunID: "same-head-new-base", PullNumber: 7, Channel: "hosted", HeadSHA: "h1"},
		{Source: nativeSource, SourceRunID: "repeat", PullNumber: 7, Channel: "cli", HeadSHA: "h1"},
		{Source: nativeSource, SourceRunID: "history-gone", PullNumber: 7, Channel: "cli", HeadSHA: "h0"},
		{Source: nativeSource, SourceRunID: "base-unseen", PullNumber: 7, Channel: "cli", HeadSHA: "h2"},
		{Source: nativeSource, SourceRunID: "size-unknown", PullNumber: 7, Channel: "cli", HeadSHA: "h3"},
		{Source: nativeSource, SourceRunID: "anchor-differs", PullNumber: 7, Channel: "cli", HeadSHA: "h1"},
		{Source: "manual", SourceRunID: "manual", PullNumber: 7, Channel: "manual", HeadSHA: "h1"},
	}
	if err := attachRunLines(ctx, tx, "p", 7, runs); err != nil || runs[0].Lines != nil {
		t.Fatalf("missing tables: err=%v lines=%v", err, runs[0].Lines)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE review_execution_evidence(id TEXT PRIMARY KEY,project_id TEXT,attempt_id TEXT)`)
	exec(`CREATE TABLE review_execution_attempts(id TEXT PRIMARY KEY,project_id TEXT,anchor_json TEXT)`)
	exec(`CREATE TABLE review_pull_versions(project_id TEXT,number INTEGER,version_revision INTEGER,head_sha TEXT,base_sha TEXT,metadata_json TEXT,PRIMARY KEY(project_id,number,version_revision))`)
	for id, anchor := range map[string][2]string{
		"old": {"h1", "b1"}, "same-head-new-base": {"h1", "b2"}, "repeat": {"h1", "b1"}, "history-gone": {"h0", "b1"},
		"base-unseen": {"h2", "b9"}, "size-unknown": {"h3", "b1"}, "anchor-differs": {"h2", "b1"}, "manual": {"h1", "b1"},
	} {
		exec(`INSERT INTO review_execution_evidence VALUES(?,'p',?)`, id, "attempt-"+id)
		exec(`INSERT INTO review_execution_attempts VALUES(?,'p',?)`, "attempt-"+id, fmt.Sprintf(`{"pull_number":7,"candidate_sha":%q,"base_sha":%q}`, anchor[0], anchor[1]))
	}
	size := func(added, removed int) string {
		return fmt.Sprintf(`{"diff":{"files":3,"additions":%d,"deletions":%d}}`, added, removed)
	}
	for _, v := range []struct {
		project    string
		number     int
		revision   int
		head, base string
		metadata   string
	}{
		{"p", 7, 1, "h1", "b1", `{}`},
		{"p", 7, 2, "h1", "b1", size(1200, 340)},
		{"p", 7, 3, "h1", "b2", size(50, 0)},
		{"p", 7, 4, "h2", "b1", size(9, 9)},
		{"p", 7, 5, "h3", "b1", `{}`},
		{"p", 7, 6, "h4", "b1", size(7777, 7777)}, // The PR's size today.
		{"p", 8, 9, "h1", "b1", size(1, 1)},
		{"q", 7, 9, "h1", "b1", size(2, 2)},
	} {
		exec(`INSERT INTO review_pull_versions VALUES(?,?,?,?,?,?)`, v.project, v.number, v.revision, v.head, v.base, v.metadata)
	}
	if err := attachRunLines(ctx, tx, "p", 7, runs); err != nil {
		t.Fatal(err)
	}
	want := map[string]RunLines{"old": {1200, 340}, "repeat": {1200, 340}, "same-head-new-base": {50, 0}}
	for _, run := range runs {
		lines, known := want[run.SourceRunID]
		if (run.Lines != nil) != known || known && *run.Lines != lines {
			t.Errorf("run %s lines = %v, want %v (known %t)", run.SourceRunID, run.Lines, lines, known)
		}
	}
}
