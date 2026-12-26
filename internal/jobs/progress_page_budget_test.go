package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestProgressHistoryPageUsesEncodedBudgetAndExactContinuation(t *testing.T) {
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
	const project, jobID = "project_1", "job_1"
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects VALUES('project_1','Test',991,'synthetic/page');
		INSERT INTO jobs(project_id,id,title,brief,status,revision,created_at,updated_at)
		VALUES('project_1','job_1','Ordinary work','','active',3,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');`); err != nil {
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
	filter := "job-progress:" + project + ":" + jobID + ":sequence-desc"
	read := func(before int64, limit, budget int) progressPage {
		t.Helper()
		tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		page, err := readCurrentProgressPage(ctx, tx, store, scope, jobID, filter, before, limit, budget)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(page)
		if err != nil || len(encoded)+1 > budget {
			t.Fatalf("page bytes=%d, budget=%d: %v", len(encoded)+1, budget, err)
		}
		return page
	}
	full := read(0, 10, maxProgressHistory)
	if len(full.Items) != 3 || full.HasMore || full.Cursor != "" {
		t.Fatalf("ordinary full page: %+v", full)
	}
	oneLimit := read(0, 1, maxProgressHistory)
	if len(oneLimit.Items) != 1 || !oneLimit.HasMore || oneLimit.Cursor == "" {
		t.Fatalf("ordinary item limit: %+v", oneLimit)
	}
	encoded, err := json.Marshal(oneLimit)
	if err != nil {
		t.Fatal(err)
	}
	budget := len(encoded) + 1
	var got []progressEntry
	var before int64
	for i := range full.Items {
		page := read(before, 10, budget)
		if len(page.Items) != 1 {
			t.Fatalf("small byte budget page %d: %+v", i, page)
		}
		got = append(got, page.Items...)
		if i+1 == len(full.Items) {
			if page.HasMore || page.Cursor != "" {
				t.Fatal("terminal page supplied continuation")
			}
			break
		}
		after, err := store.ParseCursor(scope, filter, page.Cursor)
		if err != nil || !page.HasMore || after != strconv.FormatInt(page.Items[0].Sequence, 10) {
			t.Fatalf("continuation is not the last included sequence: %q, %v", after, err)
		}
		before = page.Items[0].Sequence
	}
	if !reflect.DeepEqual(got, full.Items) {
		t.Fatalf("byte pagination changed archive: %+v / %+v", got, full.Items)
	}
}
