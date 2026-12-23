package projectmap

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type countingPlanReader struct {
	tx      *sql.Tx
	queries int
}

func (c *countingPlanReader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.queries++
	return c.tx.QueryContext(ctx, query, args...)
}

func (c *countingPlanReader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	c.queries++
	return c.tx.QueryRowContext(ctx, query, args...)
}

// PlanImportQueriesForTest plans doc as a preview would and reports how many
// database queries the plan itself made.
func PlanImportQueriesForTest(ctx context.Context, store *core.Store, project string, doc ImportDocument) (int, []ImportPlanItem, int, error) {
	doc, err := NormalizeImportDocument(doc)
	if err != nil {
		return 0, nil, 0, err
	}
	tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, nil, 0, err
	}
	defer tx.Rollback()
	current, exists, err := existingImportRecord(ctx, tx, project, doc.Source.Key)
	if err != nil {
		return 0, nil, 0, err
	}
	counter := &countingPlanReader{tx: tx}
	plan, conflicts, err := planImport(ctx, counter, project, doc, current, exists)
	return counter.queries, plan, conflicts, err
}
