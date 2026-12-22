package inbox_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestQuietCoordinatorFeedIsReadableWithoutWakeDebtAndDoesNotHideUrgentTraffic(t *testing.T) {
	f := setup(t)
	path := f.path(f.a, "inbox/"+f.recipient)
	snapshot := func(wake bool) client.InboxSnapshot {
		t.Helper()
		var result client.InboxSnapshot
		decode(t, controllerRead(t, f, path+"/snapshot?unread=true&wake_only="+fmt.Sprint(wake), true), http.StatusOK, &result)
		return result
	}
	before := snapshot(true)
	sendNotice := func(kind, branch string, pull int64, checks string) {
		t.Helper()
		err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			key := fmt.Sprintf("coordinator-test:%s:%s:%d", kind, branch, pull)
			return inbox.PublishBranchNotice(ctx, tx, core.Scope{ProjectID: f.a, PrincipalID: "service-test"},
				key, f.recipient, "Coordinator feed fact", kind, branch, pull, checks, true)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sendNotice(inbox.NoticeBranchRed, "develop", 0, "Go race")
	for _, pull := range []int64{41, 42, 43, 44} {
		sendNotice(inbox.NoticeQueuedMerge, "develop", pull, "")
	}
	sendNotice(inbox.NoticeQueuedMerge, "main", 45, "")
	sendNotice(inbox.NoticeQueuedMerge, "release", 46, "")
	if _, err := f.store.DB().Exec(`UPDATE inbox_messages SET created_at=? WHERE recipient_worker_id=?`,
		time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339Nano), f.recipient); err != nil {
		t.Fatal(err)
	}

	if got := snapshot(false); len(got.Inbox.Items) != 7 {
		t.Fatalf("quiet notices absent from inbox: %+v", got)
	}
	restarted := snapshot(true)
	if len(restarted.Inbox.Items) != 0 || restarted.EventCursor == before.EventCursor {
		t.Fatalf("quiet backlog did not advance restart position without a wake: %+v", restarted)
	}
	var page client.InboxListPage
	decode(t, controllerRead(t, f, path+"?summary=true&unacknowledged=true", true), http.StatusOK, &page)
	want := "develop red (Go race) · merged to develop #41, #42, #43 · merged to main #45 · +2 more"
	if !strings.Contains(page.Summary, want) || len(page.Items) != 7 {
		t.Fatalf("branch groups or overflow were lost: %+v", page)
	}
	readWake := func() client.WakeInboxDigest {
		t.Helper()
		var d client.WakeInboxDigest
		decode(t, f.request(http.MethodGet, path+"/wake-digest", f.clientA, f.recipient, "", nil), http.StatusOK, &d)
		return d
	}
	if d := readWake(); d.Pending != 0 || d.Oldest != nil || d.Branches != "" {
		t.Fatalf("quiet notices re-armed the wake: %+v", d)
	}
	wakeEvents := func(cursor string) core.EventPage {
		t.Helper()
		var result core.EventPage
		eventPath := f.path(f.a, "message-events") + "?include_assignments=true&include_ready=true&cursor=" + url.QueryEscape(cursor)
		decode(t, controllerRead(t, f, eventPath, true), http.StatusOK, &result)
		return result
	}
	if got := wakeEvents(before.EventCursor); len(got.Items) != 0 || got.Cursor != restarted.EventCursor {
		t.Fatalf("quiet events entered wake stream: %+v", got)
	}
	urgent := f.send(f.a, f.clientA, f.sender, f.recipient, "Urgent question", "", "urgent-after-quiet").ID
	if got := wakeEvents(restarted.EventCursor); len(got.Items) != 1 || got.Items[0].ResourceID != urgent {
		t.Fatalf("quiet restart stalled new urgent traffic: %+v", got)
	}
	if d := readWake(); d.Pending != 1 || d.OverHour != 0 || d.Oldest == nil || d.Oldest.Preview != "Urgent question" {
		t.Fatalf("quiet notice displaced urgent digest: %+v", d)
	}
	// An older wake helper refuses the branches line, so it gets the wake
	// without it.
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return inbox.PublishBranchNotice(ctx, tx, core.Scope{ProjectID: f.a, PrincipalID: "service-test"},
			"audible-red", f.sender, "develop is red", inbox.NoticeBranchRed, "develop", 0, "Go race", false)
	}); err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{"", "1"} {
		r := httptest.NewRequest(http.MethodGet, f.path(f.a, "inbox/"+f.sender)+"/wake-digest", nil)
		r.Header.Set("Authorization", "Bearer "+f.clientA)
		r.Header.Set("X-FC-Worker", f.sender)
		r.Header.Set("X-FC-Wake-Branches", header)
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		var d client.WakeInboxDigest
		decode(t, w, http.StatusOK, &d)
		if want := map[string]string{"1": "develop red (Go race)"}[header]; d.Pending != 1 || d.Branches != want {
			t.Fatalf("header %q: %+v", header, d)
		}
	}
}
