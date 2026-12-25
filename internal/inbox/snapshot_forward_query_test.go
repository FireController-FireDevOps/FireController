package inbox

import (
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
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

func TestForwardedReceiptRequiresRoomForRemainingActions(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, tc := range []struct {
		name               string
		seen, acknowledged bool
		revision           int64
		want               bool
	}{
		{"unread", false, false, math.MaxInt64 - 2, true},
		{"unread lacks room", false, false, math.MaxInt64 - 1, false},
		{"seen", true, false, math.MaxInt64 - 1, true},
		{"seen lacks room", true, false, math.MaxInt64, false},
		{"terminal", true, true, math.MaxInt64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := forwardedReceiptHasRoom(tc.seen, tc.acknowledged, tc.revision); got != tc.want {
				t.Fatalf("headroom=%v, want %v", got, tc.want)
			}
			var bad bool
			err := store.DB().QueryRowContext(ctx, `SELECT `+forwardedReceiptHeadroomViolationSQL+
				` FROM (SELECT ? AS seen, ? AS acknowledged, ? AS revision) r`,
				tc.seen, tc.acknowledged, tc.revision).Scan(&bad)
			if err != nil || bad == tc.want {
				t.Fatalf("SQL headroom=%v err=%v, want %v", !bad, err, tc.want)
			}
		})
	}
}

func TestOriginalControllerSendStreamPredicate(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, tc := range []struct {
		name, origin, event string
		revision            int64
		prior               any
		missing             bool
	}{
		{"original controller send", "controller", "message.sent", 1, nil, false},
		{"later controller delivery", "controller", "message.sent", 2, int64(1), false},
		{"original controller send required", "controller", "message.sent", 2, nil, true},
		{"controller handling is not creation", "controller", "message.seen", 2, nil, true},
		{"worker history retains audit exception", "worker", "message.seen", 2, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got bool
			if err := store.DB().QueryRowContext(t.Context(), `SELECT (`+missingOriginalControllerSendSQL+`)
			 FROM (SELECT ?1 AS origin_kind) m CROSS JOIN (SELECT ?2 AS event_type,?3 AS revision,?4 AS prior_revision) e`,
				tc.origin, tc.event, tc.revision, tc.prior).Scan(&got); err != nil || got != tc.missing {
				t.Fatal(got, err)
			}
		})
	}
}
