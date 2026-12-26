package inbox_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestPreparedMessageNormalizationPreservesTextAndTimes(t *testing.T) {
	original := inbox.PreparedMessage{SourceKey: " literal source 雪 ", ReplyToSourceKey: " parent ", SenderWorkerID: "sender", RecipientWorkerID: "recipient", Body: "  Body 雪 <literal>\n\t  ", CreatedAt: "2024-02-03T04:05:06.123456789+13:00", SeenAt: "2024-02-02T15:05:06.123456789Z", AcknowledgedAt: "2024-02-03T04:05:06.123456789+13:00"}
	// Exact equal instants with distinct offsets are legitimate original facts.
	normalized, err := inbox.NormalizePreparedMessage(original)
	if err != nil || normalized != original {
		t.Fatal("rewrote historical bytes", err)
	}
	original.SourceKey = strings.Repeat("k", 200)
	original.ReplyToSourceKey = ""
	original.Body = strings.Repeat("雪", 5461) + "a"
	if len(original.Body) != inbox.MaxBodyBytes {
		t.Fatal("boundary fixture incorrect")
	}
	if _, err = inbox.NormalizePreparedMessage(original); err != nil {
		t.Fatal("exact byte limit refused", err)
	}
	encoded, err := json.Marshal(normalized)
	if err != nil || !strings.Contains(string(encoded), `"reply_to_source_key":" parent "`) {
		t.Fatal("source wire shape changed")
	}
	for name, change := range map[string]func(*inbox.PreparedMessage){
		"blank-key": func(i *inbox.PreparedMessage) { i.SourceKey = "\t " }, "key-bytes": func(i *inbox.PreparedMessage) { i.SourceKey = strings.Repeat("雪", 67) }, "key-unicode": func(i *inbox.PreparedMessage) { i.SourceKey = string([]byte{0xff}) }, "self-reply": func(i *inbox.PreparedMessage) { i.ReplyToSourceKey = i.SourceKey }, "reply-key": func(i *inbox.PreparedMessage) { i.ReplyToSourceKey = "  " }, "missing-sender": func(i *inbox.PreparedMessage) { i.SenderWorkerID = "" }, "invalid-recipient": func(i *inbox.PreparedMessage) { i.RecipientWorkerID = " padded " }, "body-bytes": func(i *inbox.PreparedMessage) { i.Body += "b" }, "body-unicode": func(i *inbox.PreparedMessage) { i.Body = string([]byte{0xff}) }, "blank-body": func(i *inbox.PreparedMessage) { i.Body = " \t\n" }, "missing-time": func(i *inbox.PreparedMessage) { i.CreatedAt = "" }, "bad-time": func(i *inbox.PreparedMessage) { i.CreatedAt = "yesterday" }, "seen-before-created": func(i *inbox.PreparedMessage) { i.SeenAt = "2024-02-02T15:05:05Z" }, "ack-without-seen": func(i *inbox.PreparedMessage) { i.SeenAt = ""; i.AcknowledgedAt = i.CreatedAt }, "ack-before-seen": func(i *inbox.PreparedMessage) {
			i.SeenAt = "2024-02-02T15:05:08Z"
			i.AcknowledgedAt = "2024-02-02T15:05:07Z"
		},
	} {
		t.Run(name, func(t *testing.T) {
			item := original
			change(&item)
			if _, err := inbox.NormalizePreparedMessage(item); err == nil {
				t.Fatal("invalid prepared message admitted")
			}
		})
	}
}

func TestPreparedMessageOrdersFullOriginalTimestampPrecision(t *testing.T) {
	const exact = "2024-02-03T04:05:06.1234567892+13:00"
	for _, tc := range []struct {
		name, seen, ack string
		valid           bool
	}{
		{"earlier seen", "2024-02-02T15:05:06.1234567891Z", "", false},
		{"earlier ack", "2024-02-02T15:05:06.12345678920Z", "2024-02-02T15:05:06.1234567891Z", false},
		{"equal offset and trailing zeros", "2024-02-02T15:05:06.123456789200Z", "2024-02-03T04:05:06.1234567892000+13:00", true},
		{"ordered in same nanosecond", "2024-02-02T15:05:06.12345678921Z", "2024-02-02T15:05:06.1234567893Z", true},
		{"later second", "2024-02-02T15:05:07Z", "2024-02-02T15:05:07.00000000001Z", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := inbox.PreparedMessage{SourceKey: "ordinary-key", SenderWorkerID: "sender", RecipientWorkerID: "recipient", Body: "Original item", CreatedAt: exact, SeenAt: tc.seen, AcknowledgedAt: tc.ack}
			got, err := inbox.NormalizePreparedMessage(item)
			if (err == nil) != tc.valid || tc.valid && got != item {
				t.Fatalf("precision/retention: got %+v, err %v, want valid=%t", got, err, tc.valid)
			}
		})
	}
}

func TestPreparedMessagePreservesFractionAfterZeroInstant(t *testing.T) {
	item := inbox.PreparedMessage{SourceKey: "fraction", SenderWorkerID: "sender", RecipientWorkerID: "recipient", Body: "Original item",
		CreatedAt: "0001-01-01T00:00:00.0000000001Z", SeenAt: "0001-01-01T00:00:00.0000000002Z"}
	if got, err := inbox.NormalizePreparedMessage(item); err != nil || got != item {
		t.Fatalf("fraction refused or changed: %+v %v", got, err)
	}
	item.CreatedAt = "0001-01-01T00:00:00.0000000000Z"
	if _, err := inbox.NormalizePreparedMessage(item); err == nil {
		t.Fatal("actual zero instant accepted")
	}
}

// Imported messages stay valid while their recipients read, acknowledge and
// hand them on, and stop being valid once an original changes.
func TestPreparedMessageAllowsLaterHandlingOnly(t *testing.T) {
	f := setup(t)
	root := inbox.PreparedMessage{SourceKey: "root", SenderWorkerID: f.sender, RecipientWorkerID: f.recipient, Body: "Original", CreatedAt: "2024-02-03T04:05:06.123456789+13:00"}
	reply := inbox.PreparedMessage{SourceKey: "reply", ReplyToSourceKey: "root", SenderWorkerID: f.recipient, RecipientWorkerID: f.sender, Body: "Answer", CreatedAt: "2024-02-02T15:06:07Z", SeenAt: "2024-02-02T15:06:08Z"}
	other := root
	other.SourceKey = "other"
	insertImported(t, f, "root", "thread", "", root)
	insertImported(t, f, "reply", "thread", "root", reply)
	insertImported(t, f, "other", "other-thread", "", other)
	check := func(when string, valid bool) {
		t.Helper()
		for _, m := range []struct {
			id, conversation, parent string
			item                     inbox.PreparedMessage
		}{{"root", "thread", "", root}, {"reply", "thread", "root", reply}, {"other", "other-thread", "", other}} {
			if err := inbox.ValidatePreparedMessageSnapshot(t.Context(), f.store.DB(), f.a, m.id, m.conversation, m.parent, m.item); (err == nil) != valid {
				t.Fatalf("%s: %s: %v", when, m.id, err)
			}
		}
	}
	check("as imported", true)
	f.transition(f.a, f.clientA, f.recipient, "root", "seen", "")
	f.transition(f.a, f.clientA, f.sender, "reply", "ack", "")
	check("read and acknowledged", true)
	tx, err := f.store.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := inbox.ForwardOnRetirement(t.Context(), tx, core.Scope{ProjectID: f.a, WorkerID: f.sender, PrincipalID: "retirer"}, f.recipient); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check("handed on", true)
	if _, err := f.store.DB().Exec(`UPDATE inbox_messages SET body='Changed'`); err != nil {
		t.Fatal(err)
	}
	check("changed", false)
}

// Each case leaves the checked message's own row as imported, so only the reply
// chain or the recipient state can refuse it.
func TestPreparedMessageRefusesBrokenChainOrState(t *testing.T) {
	for _, tc := range []struct{ name, checked, damage string }{
		{"undamaged", "last", `SELECT 1`},
		{"ancestor is its own parent", "last", `UPDATE inbox_messages SET reply_to_message_id=id WHERE id='middle'`},
		{"root is its own parent", "last", `UPDATE inbox_messages SET reply_to_message_id=id WHERE id='root'`},
		{"cycle", "last", `UPDATE inbox_messages SET reply_to_message_id='last' WHERE id='middle'`},
		{"seen lost", "last", `UPDATE inbox_recipient_state SET seen=0,acknowledged=0 WHERE message_id='last'`},
		{"acknowledged lost", "last", `UPDATE inbox_recipient_state SET acknowledged=0 WHERE message_id='last'`},
		{"revision moved without a change", "last", `UPDATE inbox_recipient_state SET revision=2 WHERE message_id='last'`},
		{"change without a revision", "root", `UPDATE inbox_recipient_state SET seen=1 WHERE message_id='root'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			root := inbox.PreparedMessage{SourceKey: "root", SenderWorkerID: f.sender, RecipientWorkerID: f.recipient, Body: "Original", CreatedAt: "2024-02-03T04:05:06Z"}
			middle := inbox.PreparedMessage{SourceKey: "middle", ReplyToSourceKey: "root", SenderWorkerID: f.recipient, RecipientWorkerID: f.sender, Body: "Answer", CreatedAt: "2024-02-03T05:05:06Z"}
			last := inbox.PreparedMessage{SourceKey: "last", ReplyToSourceKey: "middle", SenderWorkerID: f.sender, RecipientWorkerID: f.recipient, Body: "Thanks", CreatedAt: "2024-02-03T06:05:06Z", SeenAt: "2024-02-03T06:05:07Z", AcknowledgedAt: "2024-02-03T06:05:08Z"}
			insertImported(t, f, "root", "thread", "", root)
			insertImported(t, f, "middle", "thread", "root", middle)
			insertImported(t, f, "last", "thread", "middle", last)
			if _, err := f.store.DB().Exec(tc.damage); err != nil {
				t.Fatal(err)
			}
			item, parent := last, "middle"
			if tc.checked == "root" {
				item, parent = root, ""
			}
			err := inbox.ValidatePreparedMessageSnapshot(t.Context(), f.store.DB(), f.a, tc.checked, "thread", parent, item)
			if (err == nil) != (tc.name == "undamaged") {
				t.Fatal(err)
			}
		})
	}
}

// insertImported stores a message as the removed coordination import did.
func insertImported(t *testing.T, f *fixture, id, conversation, parent string, item inbox.PreparedMessage) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	if parent == "" {
		exec(`PRAGMA foreign_keys=OFF; INSERT INTO inbox_conversations(project_id,id,root_message_id) VALUES(?,?,?)`, f.a, conversation, id)
	}
	exec(`INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at) VALUES(?,?,?,?,?,NULLIF(?,''),?,?)`,
		f.a, id, conversation, item.SenderWorkerID, item.RecipientWorkerID, parent, item.Body, item.CreatedAt)
	exec(`INSERT INTO inbox_recipient_state(project_id,message_id,worker_id,seen,acknowledged,revision) VALUES(?,?,?,?,?,1)`,
		f.a, id, item.RecipientWorkerID, item.SeenAt != "", item.AcknowledgedAt != "")
}
