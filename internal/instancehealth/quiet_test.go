package instancehealth

import (
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestQuietTimeHoldsPhoneAlertsThenSendsWhatIsStillWrong(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := opvars.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 22, 22, 0, 0, 0, time.UTC)
	end := now.Add(8 * time.Hour)
	quiet, _ := settingsmodel.Lookup(settingsmodel.QuietUntil)
	exec(`INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES('',?,1,?,'person','2026-12-22T22:00:00Z')`, quiet.StorageKey(), end.Format(time.RFC3339))
	for _, id := range []string{"still-wrong", "fixed-meanwhile"} {
		exec(`INSERT INTO instance_health_issues
 (id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
  resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES(?,'disk_low',?,'critical','open',?,?,1,'synthetic notice','','','',0,'','','')`, id, id, stamp(now), stamp(now))
	}
	var sent []string
	client := &http.Client{Transport: pushFairnessTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_, rest, _ := strings.Cut(string(body), " Issue ")
		id, _, _ := strings.Cut(rest, " opened ")
		sent = append(sent, id)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	// Each pass uses a new monitor, as after a restart.
	pass := func(at time.Time, want ...string) {
		t.Helper()
		sent = nil
		m := New(store, Config{Now: func() time.Time { return at }, Pusher: NewPusher("https://fixture.invalid/topic", client)})
		if err := m.push(ctx, at); err != nil || !slices.Equal(sent, want) {
			t.Fatalf("at %v sent %v, want %v; error %v", at, sent, want, err)
		}
	}
	pass(now)
	pass(end.Add(-time.Second))
	exec(`UPDATE instance_health_issues SET state='resolved',resolved_at=? WHERE id='fixed-meanwhile'`, stamp(end.Add(-time.Hour)))
	pass(end, "still-wrong")
	pass(end.Add(time.Minute))
}
