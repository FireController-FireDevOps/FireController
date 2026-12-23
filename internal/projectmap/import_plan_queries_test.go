package projectmap_test

import (
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
)

// A preview's database reads must not grow with the number of entries: a
// full 100-entry preview runs inside one 2-second read budget on any machine.
func TestMapImportPlanQueriesDoNotGrowWithEntries(t *testing.T) {
	f := setup(t)
	queries := map[int]int{}
	for _, size := range []int{2, 40} {
		doc := importDocument()
		doc.Source.Key = fmt.Sprintf("source-%d", size)
		item := doc.Entries[0]
		doc.Entries = nil
		for i := range size {
			next := item
			next.SourceKey = fmt.Sprintf("item-%03d", i)
			doc.Entries = append(doc.Entries, next)
		}
		f.applyImport(f.previewImport(doc), fmt.Sprintf("plan-queries-%d", size))
		// Plan explicit updates of every mapped entry: the costliest path.
		doc.Source.Snapshot = "snapshot-two"
		for i := range doc.Entries {
			doc.Entries[i].ExpectedRevision = 1
			doc.Entries[i].Entry.Title = "Approved update"
		}
		n, plan, conflicts, err := projectmap.PlanImportQueriesForTest(t.Context(), f.store, f.project, doc)
		if err != nil || conflicts != 0 || len(plan) != size {
			t.Fatal(size, n, plan, conflicts, err)
		}
		for _, p := range plan {
			if p.Action != "update" || p.Reason != "approved_update" || p.CurrentRevision != 1 {
				t.Fatalf("%d entries: %+v", size, p)
			}
		}
		queries[size] = n
	}
	if queries[2] != queries[40] {
		t.Fatalf("plan queries grow with entries: %v", queries)
	}
}
