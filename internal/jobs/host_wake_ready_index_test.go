package jobs

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestHostWakeLatestReadyUsesResourceSequenceIndex(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.DB().QueryContext(ctx, `EXPLAIN QUERY PLAN
 SELECT e.sequence FROM events e WHERE e.project_id=? AND e.sequence>?
 AND e.event_type='job.ready' AND `+hostWakeNoNewerReady+` ORDER BY e.sequence LIMIT ?`, "fixture-project", 0, 51)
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
	found := false
	for _, detail := range plan {
		if strings.Contains(detail, "SEARCH newer USING") && strings.Contains(detail, "events_job_ready_resource_sequence") && strings.Contains(detail, "project_id=? AND resource_id=? AND sequence>?") {
			found = true
		}
	}
	if !found {
		t.Fatalf("newer-ready lookup is not bounded by project, resource and sequence:\n%s", strings.Join(plan, "\n"))
	}
}
