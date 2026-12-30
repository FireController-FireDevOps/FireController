package inbox_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestWakeDigestUsesCurrentPendingInboxAndGroupsNotices(t *testing.T) {
	f := setup(t)
	send := func(key, body string) string {
		return f.send(f.a, f.clientA, f.sender, f.recipient, body, "", key).ID
	}
	backdate := func(id string, age time.Duration) {
		t.Helper()
		if _, err := f.store.DB().Exec(`UPDATE inbox_messages SET created_at=? WHERE id=?`, time.Now().Add(-age).UTC().Format(time.RFC3339Nano), id); err != nil {
			t.Fatal(err)
		}
	}
	receipt := func(id, action string) {
		t.Helper()
		decode(t, f.request(http.MethodPost, f.path(f.a, "messages/"+id+"/"+action), f.clientA, f.recipient, action+"-"+id, struct{}{}), http.StatusOK, nil)
	}
	oldest := f.sendQuestionBody(f.sender, f.recipient, "", "  Oldest\n pending  message "+strings.Repeat("界", 170)).ID
	receipt(oldest, "seen")
	backdate(oldest, 14*time.Hour)
	older := send("older-acked", "This is already acknowledged")
	backdate(older, 15*time.Hour)
	receipt(older, "ack")
	backdate(send("also-old", "Another pending message"), 2*time.Hour)
	send("fresh", "Recently received")
	makeHealth := func(key, subject, body string) string {
		t.Helper()
		var id string
		err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			id, err = inbox.PublishHealthNotice(ctx, tx, core.Scope{ProjectID: f.a, PrincipalID: "service-test"}, key, f.recipient, body, subject, true)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	backdate(makeHealth("blocker-open", "issue_blocker", "Job blocked"), 3*time.Hour)
	backdate(makeHealth("blocker-repeat", "issue_blocker", "Job still blocked"), 90*time.Minute)
	newest := makeHealth("blocker-latest", "issue_blocker", "Job still blocked again")
	ci := makeHealth("failure", "issue_ci", "CI is red")
	path := f.path(f.a, "inbox/"+f.recipient+"/wake-digest")
	read := func() client.WakeInboxDigest {
		t.Helper()
		var digest client.WakeInboxDigest
		decode(t, f.request(http.MethodGet, path, f.readonly, f.recipient, "", nil), http.StatusOK, &digest)
		return digest
	}
	d := read()
	var oldestAt time.Time
	if d.Oldest != nil {
		var err error
		oldestAt, err = time.Parse(time.RFC3339Nano, d.Oldest.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
	}
	if d.Pending != 5 || d.OverHour != 2 || d.Oldest == nil || d.Oldest.Sender != "Builder" ||
		!strings.HasPrefix(d.Oldest.Preview, "Oldest pending message ") || len([]rune(d.Oldest.Preview)) > inbox.PreviewRunes ||
		time.Since(oldestAt) < 14*time.Hour {
		t.Fatalf("unexpected pending digest: %+v", d)
	}
	if len(d.Repeated) != 1 || d.Repeated[0].Notices != 3 || d.Repeated[0].Sender != "Controller" || d.Repeated[0].Preview != "Job still blocked again" {
		t.Fatalf("repeats did not merge by subject: %+v", d.Repeated)
	}
	decode(t, f.request(http.MethodPost, f.path(f.a, "messages/"+oldest+"/ack"), f.clientA, f.recipient, "obsolete-oldest", map[string]string{"close_reason": "Superseded fixture"}), http.StatusOK, nil)
	receipt(newest, "ack")
	d = read()
	if d.Pending != 3 || d.OverHour != 1 || len(d.Repeated) != 0 || d.Oldest == nil || d.Oldest.Preview != "Another pending message" {
		t.Fatalf("acknowledgment did not refresh the digest: %+v", d)
	}
	decode(t, f.request(http.MethodGet, path, f.clientB, f.bRecipient, "", nil), http.StatusForbidden, nil)
	receipt(ci, "ack")
}
