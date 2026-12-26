package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestProgressHistoryPageUsesEncodedBudgetAndExactContinuation(t *testing.T) {
	for _, tc := range []struct{ name, project string }{
		{"ordinary", "project_1"},
		{"wide opaque", strings.Repeat("<", 256)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store, err := core.Open(ctx, filepath.Join(t.TempDir(), "progress-page"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := EnsureSchema(ctx, store); err != nil {
				t.Fatal(err)
			}
			const at = "2026-01-01T00:00:00Z"
			const jobID = "job_1"
			project := tc.project
			if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `INSERT INTO projects VALUES(?,'Test',991,'synthetic/page')`, project); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO jobs(project_id,id,title,brief,status,revision,created_at,updated_at)
					VALUES(?,'job_1','Ordinary work','','active',3,?,?)`, project, at, at); err != nil {
					return err
				}
				j := job{ID: jobID, ProjectID: project, Revision: 1}
				if err := seedEmptyProgress(ctx, tx, j); err != nil {
					return err
				}
				for rev := int64(1); rev <= 3; rev++ {
					j.Revision = rev
					p := emptyProgress()
					p.Summary = fmt.Sprintf("Ordinary review note <%d>", rev)
					if err := storeProgress(ctx, tx, j, p, fmt.Sprintf("progress_%d", rev), "actor_1", "", at); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			scope := core.Scope{ProjectID: project, PrincipalID: "actor_1"}
			cursorScope := boundedJobsCursorScope(scope)
			filter := "job-progress:" + project + ":" + jobID + ":sequence-desc"
			if cursorScope.ProjectID != scope.ProjectID {
				filter = "job-progress-compact:" + jobID + ":sequence-desc"
			}
			read := func(before int64, limit, budget int) (progressPage, error) {
				t.Helper()
				tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				return readCurrentProgressPage(ctx, tx, store, scope, cursorScope, jobID, filter, before, limit, budget)
			}
			mustRead := func(before int64, limit, budget int) progressPage {
				t.Helper()
				page, err := read(before, limit, budget)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(page)
				if err != nil || len(encoded)+1 > budget {
					t.Fatalf("page bytes=%d, budget=%d: %v", len(encoded)+1, budget, err)
				}
				return page
			}
			full := mustRead(0, 10, maxProgressHistory)
			if len(full.Items) != 3 || full.HasMore || full.Cursor != "" {
				t.Fatalf("ordinary full page: %+v", full)
			}
			oneLimit := mustRead(0, 1, maxProgressHistory)
			if len(oneLimit.Items) != 1 || !oneLimit.HasMore || oneLimit.Cursor == "" {
				t.Fatalf("ordinary item limit: %+v", oneLimit)
			}
			encoded, err := json.Marshal(oneLimit)
			if err != nil {
				t.Fatal(err)
			}
			budget := len(encoded) + 1
			// The newline and exact signed continuation reserve count toward
			// the budget. One byte below the first possible page must fail.
			if page, err := read(0, 10, budget-1); err == nil || len(page.Items) != 0 {
				t.Fatalf("one byte below first page budget accepted: %v, %+v", err, page)
			} else {
				var failure *core.Error
				if !errors.As(err, &failure) || failure.Code != "storage_unavailable" {
					t.Fatalf("wrong refusal for oversized first item: %v", err)
				}
			}
			var got []progressEntry
			var before int64
			for i := range full.Items {
				page := mustRead(before, 10, budget)
				if len(page.Items) != 1 || page.Items[0].ProjectID != project {
					t.Fatalf("small byte budget page %d lost the actual project: %+v", i, page)
				}
				got = append(got, page.Items...)
				if i+1 == len(full.Items) {
					if page.HasMore || page.Cursor != "" {
						t.Fatal("terminal page supplied continuation")
					}
					break
				}
				want := strconv.FormatInt(page.Items[0].Sequence, 10)
				after, err := store.ParseCursor(cursorScope, filter, page.Cursor)
				if err != nil || !page.HasMore || after != want || page.Cursor != store.Cursor(cursorScope, filter, want) || len(page.Cursor) > 4096 {
					t.Fatalf("continuation is not the last included sequence: %q, %v", after, err)
				}
				if cursorScope.ProjectID != scope.ProjectID {
					if _, err := store.ParseCursor(scope, "job-progress:"+project+":"+jobID+":sequence-desc", page.Cursor); err == nil {
						t.Fatal("compact cursor accepted as the legacy unbounded scope")
					}
				}
				before = page.Items[0].Sequence
			}
			if !reflect.DeepEqual(got, full.Items) {
				t.Fatalf("byte pagination changed archive: %+v / %+v", got, full.Items)
			}
		})
	}
}
