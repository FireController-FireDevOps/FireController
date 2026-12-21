package reviewexec

import (
	"database/sql"
	"testing"
)

func TestHostedContinuationDueMatchesJournaledRelease(t *testing.T) {
	const released = "2026-01-02T03:04:05.123456789Z"
	const due = "2026-01-02T03:06:05.123456789Z"
	if !continuationDueMatchesRelease(released, due) {
		t.Fatal("exact delayed continuation was rejected")
	}
	for _, other := range []string{
		"2026-01-02T03:06:05.123456788Z",
		"2026-01-02T03:06:05.123456790Z",
	} {
		if continuationDueMatchesRelease(released, other) {
			t.Errorf("non-exact continuation deadline was accepted: %q", other)
		}
	}
	if continuationDueMatchesRelease("", due) {
		t.Fatal("missing release timestamp was accepted")
	}
}

func TestHostedContinuationAuditBindsExactReleaseDelay(t *testing.T) {
	const released = "2026-01-02T03:04:05.123456789Z"
	for _, tc := range []struct {
		name string
		due  string
		ok   bool
	}{
		{"exact", "2026-01-02T03:06:05.123456789Z", true},
		{"one nanosecond early", "2026-01-02T03:06:05.123456788Z", false},
		{"one nanosecond late", "2026-01-02T03:06:05.123456790Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			c := &hostedContinuation{
				Project: "fixture-project", Root: "fixture-attempt", Operation: "fixture-operation",
				Capture: "fixture-capture", AnchorJSON: "{}", Revision: 4, Event: 1, Due: tc.due,
			}
			if _, err := db.ExecContext(ctx, `CREATE TABLE events (
				sequence INTEGER PRIMARY KEY, project_id TEXT, resource_id TEXT,
				revision INTEGER, event_type TEXT, payload_json TEXT)`); err != nil {
				t.Fatal(err)
			}
			insert := func(sequence int64, resource, kind, payload string) {
				t.Helper()
				if _, err := db.ExecContext(ctx, `INSERT INTO events VALUES (?, ?, ?, ?, ?, ?)`,
					sequence, c.Project, resource, c.Revision, kind, payload); err != nil {
					t.Fatal(err)
				}
			}
			insert(c.Event, c.Operation, "review.requested", "{}")
			insert(2, c.Root, "review.hosted_incomplete_released", encoded(map[string]string{
				"operation_id": c.Operation, "capture_sha256": c.Capture, "released_at": released,
			}))
			// Keep the qualification audit consistent with each receipt, leaving
			// the original release and accepted request events unchanged.
			insert(3, c.Root, "review.hosted_continuation_qualified", encoded(continuationProvenance(c)))
			err = validateContinuationAudit(ctx, db, c)
			if tc.ok {
				if err != nil {
					t.Fatalf("valid audit refused: %v", err)
				}
			} else if !isWaitUnavailable(err) {
				t.Fatalf("wrong release delay must refuse this otherwise matching audit, got %v", err)
			}
		})
	}
}
