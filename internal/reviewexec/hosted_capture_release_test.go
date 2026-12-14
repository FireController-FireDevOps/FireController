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
 SELECT COALESCE(` + HostedCaptureReleaseValidSQL + `,0) FROM r,a,e,o`
	for _, released := range []string{"2026-12-06T10:00:00.500000001Z", "2026-12-06T11:00:00Z"} {
		var valid bool
		if err := db.QueryRowContext(t.Context(), query, released).Scan(&valid); err != nil || !valid {
			t.Fatalf("ordinary elapsed grace was refused: %v", err)
		}
	}
}
