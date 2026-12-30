package instancehealth

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type pushFairnessTransport func(*http.Request) (*http.Response, error)

func (f pushFairnessTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestFailedPushPageYieldsAndWrapsWithoutRecordingSuccess(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	var firstPage []string
	for i := range 21 {
		id := fmt.Sprintf("due-%02d", i)
		if i < 20 {
			firstPage = append(firstPage, id)
		}
		if _, err := store.DB().Exec(`INSERT INTO instance_health_issues
 (id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
  resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES(?,'disk_low',?,'critical','open',?,?,1,'synthetic notice','','','',0,'','','')`, id, id, stamp(now), stamp(now)); err != nil {
			t.Fatal(err)
		}
	}
	var sent []string
	client := &http.Client{Transport: pushFairnessTransport(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return nil, err
		}
		_, rest, _ := strings.Cut(string(body), " Issue ")
		id, _, _ := strings.Cut(rest, " opened ")
		sent = append(sent, id)
		code := http.StatusServiceUnavailable
		if id == "due-20" {
			code = http.StatusOK
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: NewPusher("https://fixture.invalid/topic", client)})
	for i, want := range [][]string{firstPage, {"due-20"}, firstPage} {
		sent = nil
		err := m.push(ctx, now)
		if (err != nil) != (i != 1) || !slices.Equal(sent, want) {
			t.Fatalf("pass %d: attempted %v; error %v; want %v", i+1, sent, err, want)
		}
	}
	var marked int
	if err := store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE last_push_at<>''`).Scan(&marked); err != nil || marked != 1 {
		t.Fatalf("marked %d notices, want one; error %v", marked, err)
	}
	var markedID string
	if err := store.DB().QueryRow(`SELECT id FROM instance_health_issues WHERE last_push_at<>''`).Scan(&markedID); err != nil || markedID != "due-20" {
		t.Fatalf("marked notice %q, want due-20; error %v", markedID, err)
	}
}
