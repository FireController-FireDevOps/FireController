package inbox_test

import (
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestPendingInboxIndexUpgrade(t *testing.T) {
	f := setup(t)
	db := f.store.DB()
	if _, err := db.Exec(`DROP INDEX inbox_conversation_root_message;
 DROP INDEX inbox_recipient_pending;
 CREATE INDEX inbox_wake_pending ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state IN (1,2);
 UPDATE metadata SET value='16' WHERE key='schema:inbox'`); err != nil {
		t.Fatal(err)
	}
	question := f.sendQuestion(f.sender, f.recipient, "")
	f.transition(f.a, f.clientA, f.recipient, question.ID, "seen", "")
	report := f.send(f.a, f.clientA, f.sender, f.recipient, "new report", "", "")
	if err := inbox.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if ok, err := core.MatchesBaselineSchema(t.Context(), db); err != nil || !ok {
		t.Fatalf("upgraded schema differs from baseline: %v", err)
	}
	base := f.path(f.a, "inbox/"+f.recipient)
	read := func(filter string) []item {
		t.Helper()
		var result page
		decode(t, controllerRead(t, f, base+"?"+filter, true), 200, &result)
		return result.Items
	}
	if got := read("unacknowledged=true"); len(got) != 2 || got[0].ID != question.ID || got[1].ID != report.ID {
		t.Fatalf("pending after upgrade: %+v", got)
	}
	if got := read("unread=true"); len(got) != 1 || got[0].ID != report.ID {
		t.Fatalf("unread after upgrade: %+v", got)
	}
	if _, err := db.Exec("DELETE FROM inbox_recipient_state WHERE project_id=? AND message_id=?", f.a, report.ID); err != nil {
		t.Fatal(err)
	}
	for _, filter := range []string{"unread=true", "unacknowledged=true"} {
		errorCode(t, controllerRead(t, f, base+"?"+filter, true), 500, "storage_unavailable")
	}
}

func TestPendingReadsSkipHandledReports(t *testing.T) {
	f := setup(t)
	db := f.store.DB()
	db.SetMaxOpenConns(1)
	root := f.send(f.a, f.clientA, f.sender, f.recipient, "waiting", "", "")
	read := func() int32 {
		t.Helper()
		return fixturestore.PagesRead(t, db, func() {
			for _, filter := range []string{"unread=true", "unacknowledged=true"} {
				var result page
				decode(t, controllerRead(t, f, f.path(f.a, "inbox/"+f.recipient)+"?"+filter, true), 200, &result)
				if len(result.Items) != 1 || result.Items[0].ID != root.ID {
					t.Fatalf("%s: %+v", filter, result.Items)
				}
			}
			if summary, err := inbox.ReadConnectorWakeSummary(t.Context(), db, f.a, f.recipient, time.Now()); err != nil || summary.Pending != 1 {
				t.Fatalf("wake summary %+v: %v", summary, err)
			}
		})
	}
	before := read()
	if _, err := db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<2000)
 INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at)
 SELECT ?,'old_'||n,?,?,?,?,'Handled','2026-01-01T00:00:00Z' FROM seq;
 INSERT INTO inbox_recipient_state SELECT project_id,id,recipient_worker_id,1,sequence%2,2 FROM inbox_messages WHERE id GLOB 'old_*'`,
		f.a, root.ConversationID, f.sender, f.recipient, root.ID); err != nil {
		t.Fatal(err)
	}
	if after := read(); before == 0 || after > before+40 {
		t.Fatalf("pending reads visited %d pages before and %d after 2000 handled messages", before, after)
	}
}

// Count the database work of linking the first message, including SQLite's
// deferred foreign key check, on the connection observed by PagesRead.
func TestConversationRootInsertSkipsOlderConversations(t *testing.T) {
	f := setup(t)
	db := f.store.DB()
	db.SetMaxOpenConns(1)
	insert := func(first, last int) {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`WITH RECURSIVE seq(i) AS (VALUES(?) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO inbox_conversations(project_id,id,root_message_id)
 SELECT ?,printf('conv_%032x',i),printf('msg_%032x',i) FROM seq`, first, last, f.a); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,body,created_at)
 SELECT project_id,root_message_id,id,?,?,'Report','2026-01-01T00:00:00Z' FROM inbox_conversations
 WHERE project_id=? AND id BETWEEN printf('conv_%032x',?) AND printf('conv_%032x',?)`,
			f.sender, f.recipient, f.a, first, last); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	before := fixturestore.PagesRead(t, db, func() { insert(1, 1) })
	insert(2, 2001)
	after := fixturestore.PagesRead(t, db, func() { insert(2002, 2002) })
	t.Logf("inserting one root visited %d pages before and %d after 2000 conversations", before, after)
	if before == 0 || after > before+60 {
		t.Fatal("root insert work grew with conversation history")
	}
}
