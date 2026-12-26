package jobs

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestHostWakeActiveJobUsesExistingCompositeKey(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.DB().QueryContext(ctx, `EXPLAIN QUERY PLAN
 WITH c(worker_id) AS (VALUES('fixture-worker'))
 SELECT e.sequence FROM events e CROSS JOIN c WHERE e.project_id=? AND e.sequence>?
 AND e.event_type IN ('message.sent','job.ready')`+hostWakeActiveJobAttention+` ORDER BY e.sequence LIMIT ?`,
		"fixture-project", 0, 51)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, detail := range plan {
		if strings.Contains(detail, "SEARCH j USING") && strings.Contains(detail, "project_id=? AND id=?") {
			return
		}
	}
	t.Fatalf("expected exact indexed job lookup, got %v", plan)
}
