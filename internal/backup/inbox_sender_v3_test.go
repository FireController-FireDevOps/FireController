package backup

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestInboxBackupPreservesCurrentSenderPage(t *testing.T) {
	f := newRestoreFixture(t)
	f.request(t, "POST", "/api/v1/projects/"+f.project+"/messages", map[string]any{"recipient_worker_id": f.worker, "body": "Second retained worker message"})
	query := `SELECT sequence,id,body FROM inbox_messages WHERE project_id='` + f.project + `' AND sender_worker_id='` + f.worker + `' AND sequence<100 ORDER BY sequence DESC LIMIT 20`
	before := restoreRows(t, f.store.DB(), query)
	if len(before) != 2 {
		t.Fatalf("populated sender page has %d rows", len(before))
	}
	newer := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), newer.Path); err != nil {
		t.Fatal(err)
	}
	immutable := restoreTree(t, newer.Path)
	newerDestination := filepath.Join(t.TempDir(), "inactive-current")
	if _, err := Restore(t.Context(), newer.Path, newerDestination); err != nil {
		t.Fatal(err)
	}
	if version := generationRead(t, newerDestination, `SELECT value FROM metadata WHERE key='schema:inbox'`); !reflect.DeepEqual(version, [][]any{{strconv.Itoa(inbox.WorkerCreationSchemaVersion)}}) {
		t.Fatal("inactive restore changed the current Inbox schema", version)
	}
	if after := generationRead(t, newerDestination, query); !reflect.DeepEqual(after, before) {
		t.Fatal("inactive restore changed the sender page", after)
	}
	plan := generationRead(t, newerDestination, "EXPLAIN QUERY PLAN "+query)
	if len(plan) != 1 || len(plan[0]) != 4 || !strings.Contains(plan[0][3].(string), "USING INDEX inbox_sender_page") {
		t.Fatal("restored sender page cannot use the sender index", plan)
	}
	if !reflect.DeepEqual(immutable, restoreTree(t, newer.Path)) {
		t.Fatal("restore changed the sealed bundle")
	}
}

func TestInboxBackupPreservesCurrentReceiptProjection(t *testing.T) {
	f := newRestoreFixture(t)
	message := f.request(t, "POST", "/api/v1/projects/"+f.project+"/messages", map[string]any{"recipient_worker_id": f.worker, "body": "Message retained for acknowledgement"})
	f.request(t, "POST", "/api/v1/projects/"+f.project+"/messages/"+message["id"].(string)+"/ack", map[string]any{})
	const query = `SELECT m.sequence,m.body,m.outbox_state FROM inbox_messages m ORDER BY m.sequence`
	expected := restoreRows(t, f.store.DB(), query)
	if len(expected) != 2 || expected[0][2] != int64(1) || expected[1][2] != int64(3) {
		t.Fatalf("fixture did not preserve distinct genuine receipt states: %v", expected)
	}
	bundle := restoreBundle(t, f)
	newDst := filepath.Join(t.TempDir(), "inactive-current")
	if _, err := Restore(t.Context(), bundle.Path, newDst); err != nil {
		t.Fatal("restore populated current Inbox", err)
	}
	if got := generationRead(t, newDst, query); !reflect.DeepEqual(got, expected) {
		t.Fatal("inactive current Inbox changed the retained projection", got)
	}
	t.Run("refuse missing or changed worker inbox index", func(t *testing.T) {
		for _, ddl := range []string{"", `CREATE INDEX inbox_recipient_worker_page ON inbox_messages(project_id,recipient_worker_id,sequence)`} {
			modified := restoreModifiedBundle(t, bundle, `DROP INDEX inbox_recipient_worker_page;`+ddl)
			_, err := Inspect(t.Context(), modified)
			backupCode(t, err, "backup_invalid")
		}
	})

	t.Run("refuse missing root index", func(t *testing.T) {
		modified := restoreModifiedBundle(t, bundle, `DROP INDEX inbox_conversation_roots`)
		_, err := Inspect(t.Context(), modified)
		backupCode(t, err, "backup_invalid")
	})
	t.Run("refuse projection receipt mismatch", func(t *testing.T) {
		modified := restoreModifiedBundle(t, bundle, `UPDATE inbox_messages SET outbox_state=3 WHERE outbox_state=1`)
		_, err := Inspect(t.Context(), modified)
		backupCode(t, err, "backup_invalid")
	})
	t.Run("refuse incomplete projection inventory", func(t *testing.T) {
		modified := restoreModifiedBundle(t, bundle, `DROP TRIGGER inbox_outbox_receipt_update`)
		_, err := Inspect(t.Context(), modified)
		backupCode(t, err, "backup_invalid")
	})
}
