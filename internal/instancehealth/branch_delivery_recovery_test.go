package instancehealth

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestBranchRecoveryPagesPastPersistentOpenPrefix(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for n := range 201 {
			o := observation{kind: branchCIKind, subject: fmt.Sprintf("branch-%03d", n), severity: "warning", detail: "red"}
			if err := observe(ctx, tx, now, o, nil); err != nil {
				return err
			}
		}
		first, after, err := recoverableBranchIssues(ctx, tx, "")
		if err != nil {
			return err
		}
		if len(first) != 200 || after != "branch-199" {
			t.Fatalf("first page %d after %s", len(first), after)
		}
		tail, next, err := recoverableBranchIssues(ctx, tx, after)
		if err != nil {
			return err
		}
		if len(tail) != 1 || tail[0].Subject != "branch-200" || next != "" {
			t.Fatalf("second page %+v after %s", tail, next)
		}
		return reconcileFindings(ctx, tx, now, []finding{{kind: branchCIKind, ok: true, recovered: tail}})
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := store.DB().QueryContext(ctx, `SELECT subject,state FROM instance_health_issues ORDER BY subject`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for n := range 201 {
		var subject, state string
		if !rows.Next() {
			t.Fatalf("missing branch-%03d: %v", n, rows.Err())
		}
		if err := rows.Scan(&subject, &state); err != nil {
			t.Fatal(err)
		}
		wantSubject, wantState := fmt.Sprintf("branch-%03d", n), "open"
		if n == 200 {
			wantState = "resolved"
		}
		if subject != wantSubject || state != wantState {
			t.Fatalf("got %s %s, want %s %s", subject, state, wantSubject, wantState)
		}
	}
	if rows.Next() {
		t.Fatal("unexpected extra branch issue")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmedGreenBranchRecoveryDoesNotWaitForIssuePage(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for n := range 201 {
			o := observation{kind: branchCIKind, subject: fmt.Sprintf("branch-%03d", n), severity: "warning", detail: "red"}
			if err := observe(ctx, tx, now, o, nil); err != nil {
				return err
			}
		}
		if err := resolveConfirmedGreenBranch(ctx, tx, "branch-200", now); err != nil {
			return err
		}
		for _, subject := range []string{"branch-000", "branch-200"} {
			issue, err := openBranchEpisode(ctx, tx, subject)
			if err != nil || (issue.ID != "") != (subject == "branch-000") {
				t.Fatalf("open branch %s = %s err %v", subject, issue.ID, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUnwatchedBranchResolvesExactEpisodeWithItsReceipts(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		const subject = "watch-project branch-tail"
		if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: subject, severity: "warning", detail: "red"}, nil); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES (?, '{}'),(?, 'contact'),(?, 'operator')`,
			branchStatePrefix+subject, branchOpeningKey(subject), branchOperatorOpeningKey(subject)); err != nil {
			return err
		}
		// Call the specific cleanup transaction without any paged recovery.
		f := finding{keep: map[string]bool{}, branches: &branchFindings{stored: map[string]string{subject: "{}"}}}
		var isolated []error
		if err := reconcileBranchStates(ctx, tx, &f, &isolated, nil, nil, now); err != nil {
			return err
		}
		issue, err := openBranchEpisode(ctx, tx, subject)
		if err != nil || issue.ID != "" {
			t.Fatalf("unwatched episode still open: %v, %v", issue, err)
		}
		var remaining int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM metadata WHERE key IN (?,?,?)`,
			branchStatePrefix+subject, branchOpeningKey(subject), branchOperatorOpeningKey(subject)).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("unwatched receipts=%d err=%v", remaining, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
