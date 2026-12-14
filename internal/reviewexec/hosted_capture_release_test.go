package reviewexec

import (
	"database/sql"
	"testing"
)

func TestHostedReleaseValidationAcceptsElapsedEvidenceGrace(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Pure record-age checks: the release is admissible after the grace
	// even when the last transition is too recent for the 30-day branch.
	query := `WITH
 review_execution_transitions(attempt_id,created_at) AS (VALUES('attempt','2026-12-03T10:00:00Z')),
 review_hosted_observations(attempt_id,position) AS (VALUES('attempt',1),('attempt',2)),
 r(attempt_id,released_at) AS (VALUES('attempt',?)),
 a(state) AS (VALUES('completed')),
 e(id,body_json) AS (VALUES('evidence','{"capture":{"hosted":{},"capture_sha256":"final"},"recorded_at":"2026-12-03T10:00:00.500000001Z"}')),
 o(position,capture_sha256) AS (VALUES(1,'earlier'))
 SELECT COALESCE(` + HostedCaptureReleaseValidSQL(false) + `,0) FROM r,a,e,o`
	for _, tc := range []struct {
		released string
		eligible bool
	}{
		{"2026-12-06T10:00:00.500000000Z", false},
		{"2026-12-06T10:00:00.500000001Z", true},
		{"2026-12-06T11:00:00Z", true},
	} {
		var valid bool
		if err := db.QueryRowContext(t.Context(), query, tc.released).Scan(&valid); err != nil || valid != tc.eligible {
			t.Fatalf("elapsed grace at %s: got %t, want %t: %v", tc.released, valid, tc.eligible, err)
		}
	}
}

func TestHostedReleaseValidationAcceptsAgedAssignedContinuation(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	query := `WITH
 review_execution_transitions(attempt_id,created_at) AS (VALUES('attempt','2026-10-01T10:00:00Z')),
 review_hosted_continuations(root_attempt,child_operation) AS (VALUES('attempt','child')),
 review_hosted_observations(attempt_id,position) AS (VALUES('attempt',1)),
 r(attempt_id,released_at) AS (VALUES('attempt','2026-12-03T10:00:00Z')),
 a(state) AS (VALUES('failed')),
 e(id,body_json) AS (VALUES(NULL,NULL)),
 o(position,capture_sha256) AS (VALUES(1,'latest'))
 SELECT COALESCE(` + HostedCaptureReleaseValidSQL(true) + `,0) FROM r,a,e,o`
	var valid bool
	if err := db.QueryRowContext(t.Context(), query).Scan(&valid); err != nil || !valid {
		t.Fatalf("aged release after child assignment did not validate: %t, %v", valid, err)
	}
}
