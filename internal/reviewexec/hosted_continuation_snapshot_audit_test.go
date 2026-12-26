package reviewexec

import (
	"database/sql"
	"fmt"
	"testing"
)

func TestHostedContinuationSnapshotAuditsKeepProjectRootAndRevision(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `CREATE TABLE events(
		sequence INTEGER PRIMARY KEY, project_id TEXT NOT NULL, event_type TEXT NOT NULL,
		resource_id TEXT NOT NULL, revision INTEGER NOT NULL, payload_json TEXT NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}

	page := []*hostedContinuation{
		{Project: "project-a", Root: "root-one", Revision: 1},
		{Project: "project-a", Root: "root-one", Revision: 2},
		{Project: "project-a", Root: "root-two", Revision: 1},
		{Project: "project-b", Root: "root-one", Revision: 1},
	}
	const qualified = "review.hosted_continuation_qualified"
	const released = "review.hosted_incomplete_released"
	want := make(map[continuationAuditKey]continuationAuditPair)
	for i, receipt := range page {
		qbody, rbody := fmt.Sprintf(`{"qualification":%d}`, i), fmt.Sprintf(`{"release":%d}`, i)
		for _, event := range []struct{ kind, body string }{{qualified, qbody}, {released, rbody}} {
			_, err := db.ExecContext(ctx, `INSERT INTO events(project_id,event_type,resource_id,revision,payload_json) VALUES(?,?,?,?,?)`, receipt.Project, event.kind, receipt.Root, receipt.Revision, event.body)
			if err != nil {
				t.Fatal(err)
			}
		}
		want[receipt.auditKey()] = continuationAuditPair{
			qualified: continuationAuditRecord{count: 1, body: qbody},
			released:  continuationAuditRecord{count: 1, body: rbody},
		}
	}
	got, err := readContinuationSnapshotAudits(ctx, db, page)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("read %d receipt audits, want %d", len(got), len(want))
	}
	for key, records := range want {
		if got[key] != records {
			t.Errorf("audit for %+v = %+v, want %+v", key, got[key], records)
		}
	}
}
