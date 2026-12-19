package reviewexec

import (
	"database/sql"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

const enrollmentSizeFixture = `
 CREATE TABLE projects (id TEXT, github_repository_id INTEGER);
 CREATE TABLE review_current_pulls (project_id TEXT, number INTEGER, start_revision INTEGER, position INTEGER);
 CREATE TABLE review_pull_memberships (project_id TEXT, number INTEGER, start_revision INTEGER, position INTEGER, end_revision INTEGER, version_revision INTEGER);
 CREATE TABLE review_pull_versions (project_id TEXT, number INTEGER, version_revision INTEGER, state TEXT, head_sha TEXT, base_sha TEXT, base_ref TEXT, metadata_json TEXT);
 CREATE TABLE review_snapshots (project_id TEXT, revision INTEGER, snapshot_id TEXT, repository_id INTEGER, source TEXT);
 CREATE TABLE events (project_id TEXT, revision INTEGER, resource_id TEXT, event_type TEXT, payload_json TEXT);
 INSERT INTO projects VALUES ('project', 17);
 INSERT INTO review_current_pulls VALUES ('project', 2, 5, 1);
 INSERT INTO review_pull_memberships VALUES ('project', 2, 5, 1, NULL, 4);
 INSERT INTO review_pull_versions VALUES ('project', 2, 4, 'open', replace(hex(zeroblob(20)), '0', 'a'), replace(hex(zeroblob(20)), '0', 'b'), 'main', '{"diff":{"files":37}}');
 INSERT INTO review_snapshots VALUES ('project', 4, 'snapshot_four', 17, 'source-native');
 INSERT INTO events VALUES ('project', 4, 'snapshot_four', 'review.observed', '{"snapshot_id":"snapshot_four","enrollment_files":{"2":37}}');
`

func TestRetainedEnrollmentFileCount(t *testing.T) {
	pin := enrollmentSizePin{project: "project", head: strings.Repeat("a", 40), baseSHA: strings.Repeat("b", 40), baseRef: "main", source: "source-native", pull: 2, revision: 4}
	for _, test := range []struct {
		name, alter string
		change      func(*enrollmentSizePin)
		want        int64
	}{
		{name: "exact evidence", want: 37},
		{name: "foreign project", change: func(p *enrollmentSizePin) { p.project = "other" }},
		{name: "different pull", change: func(p *enrollmentSizePin) { p.pull = 3 }},
		{name: "different head", change: func(p *enrollmentSizePin) { p.head = strings.Repeat("c", 40) }},
		{name: "different base", change: func(p *enrollmentSizePin) { p.baseSHA = strings.Repeat("c", 40) }},
		{name: "different base ref", change: func(p *enrollmentSizePin) { p.baseRef = "develop" }},
		{name: "different comparison source", change: func(p *enrollmentSizePin) { p.source = "other" }},
		{name: "different version", change: func(p *enrollmentSizePin) { p.revision = 5 }},
		{name: "obsolete membership", alter: `UPDATE review_pull_memberships SET end_revision=6`},
		{name: "closed comparison", alter: `UPDATE review_pull_versions SET state='closed'`},
		{name: "repository changed", alter: `UPDATE projects SET github_repository_id=18`},
		{name: "display only", alter: `UPDATE events SET payload_json='{"snapshot_id":"snapshot_four"}'`},
		{name: "event revision moved", alter: `UPDATE events SET revision=5`},
		{name: "event payload mismatch", alter: `UPDATE events SET payload_json='{"snapshot_id":"wrong","enrollment_files":{"2":37}}'`},
		{name: "event not observation", alter: `UPDATE events SET event_type='review.queued'`},
		{name: "mismatched file count", alter: `UPDATE review_pull_versions SET metadata_json='{"diff":{"files":38}}'`},
		{name: "noninteger file count", alter: `UPDATE events SET payload_json='{"snapshot_id":"snapshot_four","enrollment_files":{"2":"37"}}'`},
		{name: "above bound", alter: `UPDATE review_pull_versions SET metadata_json='{"diff":{"files":101}}'; UPDATE events SET payload_json='{"snapshot_id":"snapshot_four","enrollment_files":{"2":101}}'`},
		{name: "duplicate event", alter: `INSERT INTO events SELECT * FROM events`},
		{name: "unavailable evidence", alter: `DROP TABLE review_snapshots`},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			if _, err := db.Exec(enrollmentSizeFixture); err != nil {
				t.Fatal(err)
			}
			if test.alter != "" {
				if _, err := db.Exec(test.alter); err != nil {
					t.Fatal(err)
				}
			}
			current := pin
			if test.change != nil {
				test.change(&current)
			}
			if got := retainedEnrollmentFileCount(t.Context(), db, current); got != test.want {
				t.Fatalf("got %d, want %d", got, test.want)
			}
		})
	}
}
