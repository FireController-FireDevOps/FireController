package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
)

func TestAttachRunFilesReadsCheckpointCount(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	runs := []RunSummary{
		{Source: nativeSource, SourceRunID: "e-cli", PullNumber: 7, Channel: "cli", HeadSHA: "h1"},
		{Source: nativeSource, SourceRunID: "e-hosted", PullNumber: 7, Channel: "hosted", HeadSHA: "h2"},
		{Source: nativeSource, SourceRunID: "e-none", PullNumber: 7, Channel: "hosted", HeadSHA: "h3"},
		{Source: nativeSource, SourceRunID: "e-other-head", PullNumber: 7, Channel: "cli", HeadSHA: "h4"},
		{Source: "manual", SourceRunID: "e-manual", PullNumber: 7, Channel: "manual", HeadSHA: "h5"},
	}
	// Before the checkpoint table exists nothing is attached.
	if err := attachRunFiles(ctx, tx, "p", runs); err != nil || runs[0].Files != nil {
		t.Fatalf("missing table: err=%v files=%v", err, runs[0].Files)
	}
	if _, err := tx.Exec(`CREATE TABLE review_checkpoint_publications(id TEXT PRIMARY KEY,project_id TEXT,evidence_id TEXT,body_json TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range [][2]string{
		{"e-cli", `{"payload":{"pull_number":7,"channel":"cli","head_sha":"h1","files":27}}`},
		{"e-hosted", `{"payload":{"pull_number":7,"channel":"hosted","head_sha":"h2","files":1}}`},
		{"e-none", `{"payload":{"pull_number":7,"channel":"hosted","head_sha":"h3"}}`},
		{"e-other-head", `{"payload":{"pull_number":7,"channel":"cli","head_sha":"zz","files":9}}`},
		{"e-manual", `{"payload":{"pull_number":7,"channel":"manual","head_sha":"h5","files":3}}`},
	} {
		if _, err := tx.Exec(`INSERT INTO review_checkpoint_publications VALUES(?,?,?,?)`, "pub-"+row[0], "p", row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := attachRunFiles(ctx, tx, "p", runs); err != nil {
		t.Fatal(err)
	}
	want := []int64{27, 1, -1, -1, -1}
	for i, run := range runs {
		got := int64(-1)
		if run.Files != nil {
			got = *run.Files
		}
		if got != want[i] {
			t.Errorf("run %s files = %d, want %d", run.SourceRunID, got, want[i])
		}
	}
}

func TestAttachRunFilesUsesExactNativeCLIInventoryBeforeCheckpoint(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, statement := range []string{
		`CREATE TABLE review_execution_evidence(id TEXT PRIMARY KEY, project_id TEXT, operation_id TEXT, attempt_id TEXT, body_json TEXT)`,
		`CREATE TABLE review_operations(id TEXT PRIMARY KEY, project_id TEXT, pull_number INTEGER, head_sha TEXT, channel TEXT)`,
		`CREATE TABLE review_execution_attempts(id TEXT PRIMARY KEY, project_id TEXT, operation_id TEXT)`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	files := make([]string, 16)
	for i := range files {
		files[i] = fmt.Sprintf("src/file-%02d.go", i)
	}
	pendingFix := int64(1)
	runs := []RunSummary{
		{Source: nativeSource, SourceRunID: "adjudicate", PullNumber: 197, Channel: "cli", HeadSHA: "exact", Outcome: "completed", Complete: true},
		{Source: nativeSource, SourceRunID: "fixes", PullNumber: 197, Channel: "cli", HeadSHA: "exact", Outcome: "completed", Complete: true, Finalized: true, CurrentPendingFixes: &pendingFix},
		{Source: nativeSource, SourceRunID: "finished", PullNumber: 197, Channel: "cli", HeadSHA: "exact", Outcome: "completed", Complete: true, Finalized: true},
		{Source: nativeSource, SourceRunID: "partial", PullNumber: 197, Channel: "cli", HeadSHA: "exact", Outcome: "failed"},
		{Source: nativeSource, SourceRunID: "empty", PullNumber: 197, Channel: "cli", HeadSHA: "exact", Outcome: "failed"},
		{Source: nativeSource, SourceRunID: "older", PullNumber: 197, Channel: "cli", HeadSHA: "exact", Outcome: "completed", Complete: true},
		{Source: nativeSource, SourceRunID: "hosted", PullNumber: 197, Channel: "hosted", HeadSHA: "exact", Outcome: "completed", Complete: true},
	}
	for _, run := range runs {
		head, reviewed := run.HeadSHA, files
		if run.SourceRunID == "older" {
			head = "older-comparison"
		}
		if run.SourceRunID == "empty" {
			reviewed = []string{}
		}
		if run.SourceRunID == "partial" {
			reviewed = files[:2]
		}
		id, op, attempt := run.SourceRunID, "operation-"+run.SourceRunID, "attempt-"+run.SourceRunID
		anchor := map[string]any{"head_sha": head, "pull_number": run.PullNumber}
		capture := map[string]any{"expected_anchor": anchor, "review": map[string]any{"ReviewedFiles": reviewed}}
		body, err := json.Marshal(map[string]any{
			"id": id, "project_id": "p", "operation_id": op, "attempt_id": attempt, "anchor": anchor, "capture": capture,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range []struct {
			q    string
			args []any
		}{
			{`INSERT INTO review_execution_evidence VALUES(?,?,?,?,?)`, []any{id, "p", op, attempt, string(body)}},
			{`INSERT INTO review_operations VALUES(?,?,?,?,?)`, []any{op, "p", run.PullNumber, head, run.Channel}},
			{`INSERT INTO review_execution_attempts VALUES(?,?,?)`, []any{attempt, "p", op}},
		} {
			if _, err := tx.Exec(entry.q, entry.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := attachRunFiles(ctx, tx, "p", runs); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{16, 16, 16, 2, -1, -1, -1} {
		got := int64(-1)
		if runs[i].Files != nil {
			got = *runs[i].Files
		}
		if got != want {
			t.Errorf("run %q files=%d, want %d", runs[i].SourceRunID, got, want)
		}
	}
}
