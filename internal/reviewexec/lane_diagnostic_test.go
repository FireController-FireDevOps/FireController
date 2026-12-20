package reviewexec

import (
	"context"
	"database/sql"
	"github.com/benhook1013/FireController/internal/reviewprovider"
	"strings"
	"testing"
)

func TestLaneDiagnosticReadsExactRetainedHeadAndUnknownSuffix(t *testing.T) {
	f := selectionFixture(t)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		c, rev, err := readConfiguration(ctx, tx, attemptProject)
		if err != nil {
			return err
		}
		var repo int64
		if err = tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, attemptProject).Scan(&repo); err != nil {
			return err
		}
		p := SourcePlan{Repository: reviewprovider.Repository{ID: repo}, Pull: reviewprovider.Pull{RepositoryID: repo, Number: 2, State: "open", HeadSHA: head, BaseSHA: base, BaseRef: "main", ChangedFiles: 5}, ParentSHA: base, ObservedAt: stamp()}
		return writeFrontFrame(ctx, tx, Run{ProjectID: attemptProject, Channel: "cli", ConfigurationRevision: rev}, repo, c, runChoice{prefix: []SourcePlan{p}})
	})
	if err != nil {
		t.Fatal(err)
	}
	before := selectionCounts(t, f)
	out, err := f.e.ReadLaneDiagnostic(t.Context(), selectionScope(t, f, attemptProject, f.reader, "read"), "cli")
	if err != nil || len(out.Candidates) != 2 || out.SourceComplete || out.Candidates[0].HeadSHA != head || out.Candidates[0].SourceObservedAt == "" || out.Candidates[1].LocalState != "unknown" || out.Candidates[1].HeadSHA != "" {
		t.Fatal(out, err)
	}
	if after := selectionCounts(t, f); after != before {
		t.Fatal(before, after)
	}
}
