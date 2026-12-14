package reviewexec

import (
	"database/sql"
	"testing"
)

func TestInstalledHostedIssuanceStampFencesOnlyTheBoundGrant(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE review_round_operation_bindings (operation_id TEXT,project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,grant_revision INTEGER)`)
	exec(`CREATE TABLE review_round_external_credits (batch_id TEXT,project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,completed_at TEXT)`)
	exec(`INSERT INTO review_round_operation_bindings VALUES
	  ('review_operation_original','p',2,'hosted',1,1),('new','p',2,'hosted',1,1),('new-grant','p',2,'hosted',1,2),('other','q',2,'hosted',1,1)`)
	exec(`INSERT INTO review_round_external_credits VALUES
	  ('review_operation_original','p',2,'hosted',1,'2026-11-17T12:00:00.1Z'),
	  ('settlement','p',2,'hosted',1,'2026-11-17T12:00:02Z')`)
	const earlier = "2026-11-17T12:00:00Z"
	const boundary = "2026-11-17T12:00:00.1Z"
	const later = "2026-11-17T12:00:00.100000001Z"
	for _, test := range []struct{ op, at, want string }{
		{"new", earlier, boundary},
		{"new", later, later},
		{"new-grant", earlier, earlier},
		{"other", earlier, earlier},
		{"unbound", earlier, earlier},
	} {
		if got, err := installedLateHostedIssuanceStamp(t.Context(), db, test.op, test.at); err != nil || got != test.want {
			t.Fatalf("%+v: got %q, %v", test, got, err)
		}
	}
}
