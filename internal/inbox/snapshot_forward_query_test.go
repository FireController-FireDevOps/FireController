package inbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/core"
)

func TestInstalledV7ForwardedDeliveryPlanProbesProjectAndResource(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	rows, err := store.DB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+installedV7ForwardedDeliverySQL, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	var scanEvents, seekForward bool
	for rows.Next() {
		var node, parent, unused int
		var detail string
		if err := rows.Scan(&node, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
		scanEvents = scanEvents || strings.HasPrefix(detail, "SCAN e")
		seekForward = seekForward || (strings.HasPrefix(detail, "SEARCH f ") &&
			strings.Contains(detail, "project_id=?") && strings.Contains(detail, "resource_id=?"))
		if strings.HasPrefix(detail, "SEARCH e USING INDEX events_project_sequence (project_id=?") {
			t.Fatalf("plan scans the project event range for each forward: %s", detail)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !scanEvents || !seekForward {
		t.Fatalf("expected one event pass with forward-key probes; plan:\n%s", strings.Join(details, "\n"))
	}
	t.Logf("SQLite plan:\n%s", strings.Join(details, "\n"))
}
