package instancehealth

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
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

func TestBranchMonitorRecoveryAdvancesPastOpenWatchedPrefix(t *testing.T) {
	checkBranchMonitorRecoveryPastPrefix(t, false)
}

func checkBranchMonitorRecoveryPastPrefix(t *testing.T, confirmedGreen bool) {
	t.Helper()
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
	subject := func(n int) string { return branchHealthSubject(branchSubject(fmt.Sprintf("project-%03d", n), "main")) }
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for n := range 201 {
			if n < 200 || confirmedGreen {
				project := fmt.Sprintf("project-%03d", n)
				if _, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES(?,?,?,?)", project, project, n+1, "owner/"+project); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, "INSERT INTO project_watched_branches VALUES(?, ?, 1, 'synthetic', ?)", project, `["main"]`, now.Format(time.RFC3339)); err != nil {
					return err
				}
			}
			if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: subject(n), severity: "warning", detail: "red"}, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := New(store, Config{BranchCI: func(_ context.Context, project string) BranchCIReader {
		if confirmedGreen && project == "project-200" {
			return greenTailReader{}
		}
		return nil
	}})
	for pass, wantCursor := range []string{subject(199), ""} {
		if committed, err := m.reconcileBranchDetector(ctx, now.Add(time.Duration(pass+1)*Tick)); err != nil || !committed {
			t.Fatalf("pass %d: committed=%v err=%v", pass+1, committed, err)
		}
		if m.branchRecoveryAfter != wantCursor {
			t.Fatalf("pass %d cursor=%q want %q", pass+1, m.branchRecoveryAfter, wantCursor)
		}
		for n := range 201 {
			want := "open"
			if n == 200 && (pass == 1 || confirmedGreen) {
				want = "resolved"
			}
			var got string
			if err := store.DB().QueryRowContext(ctx, "SELECT state FROM instance_health_issues WHERE kind=? AND subject=?", branchCIKind, subject(n)).Scan(&got); err != nil || got != want {
				t.Fatalf("pass %d subject %q: got %q, want %q, err=%v", pass+1, subject(n), got, want, err)
			}
		}
	}
}

func TestConfirmedGreenBranchRecoveryDoesNotWaitForIssuePage(t *testing.T) {
	checkBranchMonitorRecoveryPastPrefix(t, true)
}

type greenTailReader struct{}

func (greenTailReader) BranchRepository(_ context.Context, repo string) (reviewprovider.Repository, error) {
	return reviewprovider.Repository{ID: 201, FullName: repo}, nil
}
func (greenTailReader) BranchHead(context.Context, string, string) (string, error) {
	return strings.Repeat("a", 40), nil
}
func (greenTailReader) CIResults(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "ordinary check", Status: "completed", Conclusion: "success"},
	}}, nil
}
func (greenTailReader) ActionsRunsForHead(_ context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	return reviewprovider.ActionsHeadInventory{Repository: repo, RepositoryID: id, HeadSHA: head, Runs: []reviewprovider.ActionsHeadRun{
		{CheckSuiteID: 10, WorkflowID: 100, RunNumber: 10, RunAttempt: 1, Status: "completed", Conclusion: "success", Event: "push", HeadBranch: "main"},
	}}, nil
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
		original, err := openBranchEpisode(ctx, tx, subject)
		if err != nil || original.ID == "" {
			t.Fatalf("original watched episode not found: %v, %v", original, err)
		}
		const other = "watch-project kept-branch"
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects VALUES ('watch-project', 'Watch project', 201, 'owner/watch-project')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_watched_branches VALUES ('watch-project', '["kept-branch"]', 1, 'test', ?)`, now.Format(time.RFC3339)); err != nil {
			return err
		}
		if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: other, severity: "warning", detail: "unrelated red"}, nil); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES (?, '{}'),(?, 'other contact'),(?, 'other operator')`,
			branchStatePrefix+other, branchOpeningKey(other), branchOperatorOpeningKey(other)); err != nil {
			return err
		}
		otherBefore, err := openBranchEpisode(ctx, tx, other)
		if err != nil || otherBefore.ID == "" {
			t.Fatalf("unrelated watched episode not found: %v, %v", otherBefore, err)
		}
		// Call the specific cleanup transaction without any paged recovery.
		f := finding{keep: map[string]bool{branchHealthSubject(other): true}, branches: &branchFindings{stored: map[string]string{subject: "{}", other: "{}"}}}
		var isolated []error
		if err := reconcileBranchStates(ctx, tx, &f, &isolated, now); err != nil {
			return err
		}
		issue, err := openBranchEpisode(ctx, tx, subject)
		if err != nil || issue.ID != "" {
			t.Fatalf("unwatched episode still open: %v, %v", issue, err)
		}
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM instance_health_issues WHERE id=?`, original.ID).Scan(&state); err != nil || state != "resolved" {
			t.Fatalf("original episode should remain resolved: id=%s state=%q err=%v", original.ID, state, err)
		}
		var remaining int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM metadata WHERE key IN (?,?,?)`,
			branchStatePrefix+subject, branchOpeningKey(subject), branchOperatorOpeningKey(subject)).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("unwatched receipts=%d err=%v", remaining, err)
		}
		otherAfter, err := openBranchEpisode(ctx, tx, other)
		if err != nil || otherAfter.ID != otherBefore.ID {
			t.Fatalf("unrelated open episode changed: before=%v after=%v err=%v", otherBefore, otherAfter, err)
		}
		for key, want := range map[string]string{
			branchStatePrefix + other: "{}", branchOpeningKey(other): "other contact", branchOperatorOpeningKey(other): "other operator",
		} {
			var got string
			if err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, key).Scan(&got); err != nil || got != want {
				t.Fatalf("unrelated receipt %q changed: got=%q want=%q err=%v", key, got, want, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
