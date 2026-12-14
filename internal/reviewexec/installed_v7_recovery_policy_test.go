package reviewexec

import (
	"database/sql"
	"testing"
)

func TestInstalledV7RecoveryUsesPolicyAndCreditEventOrder(t *testing.T) {
	const before = "2026-11-17T11:59:59Z"
	const after = "2026-11-17T12:00:01Z"
	for _, scenario := range []struct {
		name           string
		closed         bool
		creditSequence int
		want           bool
	}{
		{"later grant does not reopen historical policy", true, 0, true},
		{"earlier exact credit proves capacity despite its later timestamp", false, 2, true},
		{"later credit does not fill historical capacity despite its earlier timestamp", false, 5, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`CREATE TABLE events (sequence INTEGER PRIMARY KEY,project_id TEXT,event_type TEXT,resource_id TEXT,revision INTEGER,payload_json TEXT,created_at TEXT)`)
			exec(`CREATE TABLE review_operations (project_id TEXT,id TEXT,reason TEXT)`)
			exec(`CREATE TABLE review_round_changes (project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,revision INTEGER,body_json TEXT)`)
			exec(`CREATE TABLE review_round_completions(project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,ordinal INTEGER,evidence_id TEXT,completed_at TEXT)`)
			exec(`CREATE TABLE review_round_external_credits(project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,ordinal INTEGER,batch_id TEXT,completed_at TEXT)`)
			exec(`INSERT INTO review_operations VALUES ('project','recovery','hosted_retained_evidence_recovered')`)
			old := RoundControl{ProjectID: "project", PullNumber: 2, Channel: "hosted", Configured: true, Revision: 1, Epoch: 1, Closed: scenario.closed, Maximum: 1, Taper: 2, ActorID: "actor", CreatedAt: before, UpdatedAt: before}
			new := old
			new.Revision, new.Closed, new.Maximum = 2, false, 2
			exec(`INSERT INTO review_round_changes VALUES ('project',2,'hosted',1,1,?),('project',2,'hosted',1,2,?)`, encodeRoundHistory(old, true), encodeRoundHistory(new, true))
			exec(`INSERT INTO events VALUES
			  (1,'project','reviews.rounds_configured','2/hosted',1,'{"pull_number":2,"channel":"hosted","revision":1}',?),
			  (3,'project','review.evidence.finalized','recovered-evidence',1,'{"finding":-1}','2026-11-17T12:00:00Z'),
			  (4,'project','reviews.rounds_configured','2/hosted',2,'{"pull_number":2,"channel":"hosted","revision":2}',?)`, before, before)
			if scenario.creditSequence != 0 {
				at := before
				if scenario.creditSequence == 2 {
					at = after
				}
				exec(`INSERT INTO review_round_external_credits VALUES ('project',2,'hosted',1,1,'settlement',?)`, at)
				exec(`INSERT INTO events VALUES (?,'project','reviews.external_hosted_settled','settlement',1,'{"pull_number":2,"round_counted":true,"run_ids":["run"]}',?)`, scenario.creditSequence, at)
			}
			got, err := installedV7RecoveryHadNoRound(t.Context(), db, "project", 2, 1, "recovery", "recovered-evidence", 3)
			if err != nil || got != scenario.want {
				t.Fatalf("historical no-credit proof=%v error=%v, want %v", got, err, scenario.want)
			}
		})
	}
}
