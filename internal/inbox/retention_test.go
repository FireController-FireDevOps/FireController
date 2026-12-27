package inbox_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/maintenance"
	"github.com/FireController-FireDevOps/FireController/internal/retention"
)

func TestPruneAcknowledgedConversationsDeletesOnlyFullyAcknowledged(t *testing.T) {
	f := setup(t)
	root := f.send(f.a, f.clientA, f.sender, f.recipient, "synthetic-root", "", "")
	reply := f.send(f.a, f.clientA, f.recipient, f.sender, "synthetic-reply", root.ID, "")
	open := f.send(f.a, f.clientA, f.sender, f.recipient, "synthetic-open", "", "")
	f.transition(f.a, f.clientA, f.recipient, root.ID, "ack", "")
	later := time.Now().Add(time.Hour)
	// A conversation with an unacknowledged reply stays whole.
	if n, err := inbox.PruneAcknowledgedConversations(t.Context(), f.store, later, false); err != nil || len(n) != 0 && n["inbox_conversations"] != 0 {
		t.Fatal("conversation with an unacknowledged message pruned", n, err)
	}
	f.transition(f.a, f.clientA, f.sender, reply.ID, "ack", "")
	if n, err := inbox.PruneAcknowledgedConversations(t.Context(), f.store, time.Now().Add(-time.Hour), false); err != nil || n["inbox_conversations"] != 0 {
		t.Fatal("recent conversation pruned", n, err)
	}
	want := map[string]int64{"inbox_conversations": 1, "inbox_messages": 2, "inbox_recipient_state": 2, "inbox_attention": 0, "events": 4}
	n, err := inbox.PruneAcknowledgedConversations(t.Context(), f.store, later, true)
	if err != nil || len(n) != len(want) {
		t.Fatal("dry run", n, err)
	}
	for table, count := range want {
		if n[table] != count {
			t.Fatal("dry run miscounted", table, n)
		}
	}
	if n, err = inbox.PruneAcknowledgedConversations(t.Context(), f.store, later, false); err != nil || n["inbox_conversations"] != 1 || n["inbox_messages"] != 2 || n["events"] != 4 {
		t.Fatal("acknowledged conversation not pruned", n, err)
	}
	var left int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=?`, f.a).Scan(&left); err != nil || left != 1 {
		t.Fatal("wrong messages left", left, err)
	}
	if page := f.inbox(f.a, f.clientA, f.recipient, ""); len(page.Items) != 1 || page.Items[0].ID != open.ID {
		t.Fatal("open message lost", page)
	}
	if err := inbox.ValidateSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal("pruned inbox fails snapshot validation", err)
	}
}

func TestConversationRetentionPreservesReplayOfRecentAcknowledgement(t *testing.T) {
	f := setup(t)
	sent := f.send(f.a, f.clientA, f.sender, f.recipient, "old report", "", "")
	old := time.Now().UTC().Add(-100 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := f.store.DB().Exec("UPDATE inbox_messages SET created_at=? WHERE id=?", old, sent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec("UPDATE events SET created_at=? WHERE resource_id=?", old, sent.ID); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		var result snapshotResponse
		decode(t, f.request("GET", f.path(f.a, "inbox/"+f.recipient+"/snapshot"), f.clientA, f.recipient, "", nil), 200, &result)
		return result.EventCursor
	}
	before := snapshot()
	f.transition(f.a, f.clientA, f.recipient, sent.ID, "ack", "")
	after := snapshot()
	prune := func(horizon, elapsed time.Duration, dryRun bool) int64 {
		t.Helper()
		cfg := maintenance.Passes(f.store, f.directory, retention.Config{ReviewInternals: horizon})
		if horizon == 0 {
			horizon = retention.DefaultReviewInternals
		}
		n, err := cfg.Internals(t.Context(), time.Now().Add(elapsed-horizon), dryRun)
		if err != nil {
			t.Fatal(err)
		}
		return n["inbox_conversations"]
	}
	if prune(24*time.Hour, 2*24*time.Hour, true) != 0 || prune(0, 0, false) != 0 {
		t.Fatal("pruned a replayable acknowledgement")
	}
	for _, cursor := range []string{before, after} {
		var page core.EventPage
		path := f.path(f.a, "message-events") + "?cursor=" + url.QueryEscape(cursor)
		decode(t, f.request("GET", path, f.clientA, f.recipient, "", nil), 200, &page)
		if cursor == before && (len(page.Items) != 1 || page.Items[0].Type != "message.acknowledged" || page.Items[0].ResourceID != sent.ID) {
			t.Fatalf("missing acknowledgement: %+v", page)
		}
		if cursor == after && len(page.Items) != 0 {
			t.Fatalf("repeated acknowledgement: %+v", page)
		}
	}
	if prune(0, 8*24*time.Hour, false) != 1 {
		t.Fatal("old conversation remained after replay expired")
	}
}

func TestPruneRequiresProofOfAge(t *testing.T) {
	f := setup(t)
	sent := f.send(f.a, f.clientA, f.sender, f.recipient, "report", "", "")
	f.transition(f.a, f.clientA, f.recipient, sent.ID, "ack", "")
	cutoff := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := f.store.DB().Exec("UPDATE events SET created_at=? WHERE resource_id=?", cutoff.Add(-time.Hour).Format(time.RFC3339Nano), sent.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		created string
		want    int64
	}{
		{"unknown", 0},
		{"2026-01-01T00:00:00,001Z", 0},
		{"2025-12-31T23:59:59,999Z", 1},
	} {
		if _, err := f.store.DB().Exec("UPDATE inbox_messages SET created_at=? WHERE project_id=? AND id=?", tc.created, f.a, sent.ID); err != nil {
			t.Fatal(err)
		}
		n, err := inbox.PruneAcknowledgedConversations(t.Context(), f.store, cutoff, true)
		if err != nil || n["inbox_messages"] != tc.want {
			t.Errorf("created %q: got %v %v, want %d", tc.created, n, err, tc.want)
		}
	}
}
