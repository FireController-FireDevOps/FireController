package inbox_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestQuietContactFeedIsReadableWithoutWakeDebtAndDoesNotHideUrgentTraffic(t *testing.T) {
	f := setup(t)
	path := f.path(f.a, "inbox/"+f.recipient)
	snapshot := func(wake bool) client.InboxSnapshot {
		t.Helper()
		var result client.InboxSnapshot
		decode(t, controllerRead(t, f, path+"/snapshot?unread=true&wake_only="+fmt.Sprint(wake), true), http.StatusOK, &result)
		return result
	}
	before := snapshot(true)
	sendContact := func(kind, branch string, pull int64, checks string) {
		t.Helper()
		err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			key := fmt.Sprintf("contact-test:%s:%s:%d", kind, branch, pull)
			return inbox.PublishContactNotice(ctx, tx, core.Scope{ProjectID: f.a, PrincipalID: "service-test"},
				key, f.recipient, "Contact feed fact", kind, branch, pull, checks, true)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sendContact(inbox.ContactRed, "develop", 0, "Go race")
	for _, pull := range []int64{41, 42, 43, 44} {
		sendContact(inbox.ContactMerge, "develop", pull, "")
	}
	sendContact(inbox.ContactMerge, "main", 45, "")
	sendContact(inbox.ContactMerge, "release", 46, "")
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
	if d := readWake(); d.Pending != 0 || d.Oldest != nil || d.Contact != "" {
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
}
