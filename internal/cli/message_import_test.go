package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore/retiredcoordimport"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestRetainedImportedMessageCLIHistoricalPendingStateAndReplay(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "historical-messages")
	sender := f.worker(t, project, "Sender")
	recipient := f.worker(t, project, "Recipient")
	if e := coordimport.EnsureSchema(t.Context(), f.store); e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	retiredcoordimport.Register(mux, f.store)
	f.handler = mux
	srv := httptest.NewServer(f.handler)
	defer srv.Close()
	profiles := mutationProfiles(t, f, srv.URL, map[string][2]string{"sender": {project, sender}, "recipient": {project, recipient}})
	zero := int64(0)
	batch := coordimportmodel.Batch{Version: 1, RepositoryID: 1, ExpectedRevision: &zero, Source: "selected message archive", SourceSHA256: strings.Repeat("a", 64), Jobs: []coordimportmodel.PreparedJob{}, Messages: []coordimportmodel.PreparedMessage{
		{SourceKey: "reply", ReplyToSourceKey: "root", SenderWorkerID: recipient, RecipientWorkerID: sender, Body: "  preserved historical reply 雪  ", CreatedAt: "2024-01-02T03:05:00+13:00", SeenAt: "2024-01-02T03:06:00+13:00", AcknowledgedAt: "2024-01-02T03:07:00+13:00"},
		{SourceKey: "root", SenderWorkerID: sender, RecipientWorkerID: recipient, Body: "  original pending message  ", CreatedAt: "2024-01-02T03:04:00+13:00"},
	}}
	raw, _ := json.Marshal(batch)
	binding, err := profile.LoadBinding(profiles, "sender")
	if err != nil {
		t.Fatal(err)
	}
	legacy, connectErr := client.New(t.Context(), binding)
	if connectErr != nil {
		t.Fatal(connectErr)
	}
	defer legacy.Close()
	provider := f.resolverHit.Load()
	var eventsBefore int
	if e := f.store.DB().QueryRow(`SELECT count(*) FROM events`).Scan(&eventsBefore); e != nil {
		t.Fatal(e)
	}
	preview, previewErr := legacy.PreviewCoordinationImport(t.Context(), raw)
	if previewErr != nil || preview.Counts.Messages != 2 || preview.Counts.NewMessages != 2 {
		t.Fatal("retained message-only fixture preview failed", previewErr)
	}
	receipt, applyErr := legacy.ApplyCoordinationImport(t.Context(), "historical-messages", preview.PreviewSHA256, raw)
	if applyErr != nil || receipt.Counts.NewMessages != 2 || len(receipt.MessageMappings) != 2 || receipt.MessageMappings[0].SourceKey != "reply" || receipt.MessageMappings[0].ConversationID != receipt.MessageMappings[1].ConversationID {
		t.Fatal("retained message fixture receipt lost graph", applyErr)
	}
	mapping := receipt.MessageMappings[1]
	var seen, ack bool
	if e := f.store.DB().QueryRow(`SELECT seen,acknowledged FROM inbox_recipient_state WHERE project_id=? AND message_id=?`, project, mapping.MessageID).Scan(&seen, &ack); e != nil || seen || ack {
		t.Fatal("import silently handled pending message", e)
	}
	code, out, stderr := mutationInvoke(t, profiles, "recipient", "inbox", "list", "--unread", "--unacknowledged")
	if code != 0 || stderr != "" || !strings.Contains(out, mapping.MessageID) || !strings.Contains(out, "original pending message") {
		t.Fatal("imported pending message not discoverable", code, out, stderr)
	}
	// Import metadata and the pending recipient's inbox resync are recorded
	// without replaying either historical send.
	var newEvents, sends, imports, resyncs int
	if e := f.store.DB().QueryRow(`SELECT count(*),
		coalesce(sum(CASE WHEN event_type='message.sent' THEN 1 ELSE 0 END),0),
		coalesce(sum(CASE WHEN event_type='coordination.imported' AND resource_id=? THEN 1 ELSE 0 END),0),
		coalesce(sum(CASE WHEN event_type='inbox.resync' AND resource_id=? THEN 1 ELSE 0 END),0)
		FROM events`, project, recipient).Scan(&newEvents, &sends, &imports, &resyncs); e != nil {
		t.Fatal(e)
	}
	if newEvents != eventsBefore+2 || sends != 0 || imports != 1 || resyncs != 1 {
		t.Fatalf("unexpected import events: before=%d after=%d sends=%d imports=%d recipient resyncs=%d", eventsBefore, newEvents, sends, imports, resyncs)
	}
	mutationSuccess(t, profiles, "recipient", "inbox", "ack", mapping.MessageID, "--key", "handle-imported-pending")
	replay, replayErr := legacy.ApplyCoordinationImport(t.Context(), "historical-messages", preview.PreviewSHA256, raw)
	if replayErr != nil || replay.Revision != 1 {
		t.Fatal("retained private fixture exact replay failed", replayErr)
	}
	if e := f.store.DB().QueryRow(`SELECT seen,acknowledged FROM inbox_recipient_state WHERE project_id=? AND message_id=?`, project, mapping.MessageID).Scan(&seen, &ack); e != nil || !seen || !ack {
		t.Fatal("replay erased later handling", e)
	}
	if f.resolverHit.Load() != provider {
		t.Fatal("historical message import touched provider")
	}
}
