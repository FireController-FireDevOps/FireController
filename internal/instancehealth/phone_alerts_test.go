package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func phoneAlertStore(t *testing.T) *core.Store {
	t.Helper()
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestEverySentPhoneAlertIsListedAndRefusedOnesAreNot(t *testing.T) {
	store := phoneAlertStore(t)
	now := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	status := http.StatusServiceUnavailable
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer receiver.Close()
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: NewPusher(receiver.URL, receiver.Client())})
	if _, err := store.DB().Exec(`INSERT INTO instance_health_issues
 (id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES('issue-1','disk_low','','critical','open',?,?,1,'Disk is full.','','','',0,'','','')`, stamp(now), stamp(now)); err != nil {
		t.Fatal(err)
	}
	titles := func() (out []string) {
		t.Helper()
		rows, err := store.DB().Query(`SELECT title FROM phone_alerts ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var title string
			if err := rows.Scan(&title); err != nil {
				t.Fatal(err)
			}
			out = append(out, title)
		}
		return out
	}
	if err := m.push(t.Context(), now); err == nil || len(titles()) != 0 {
		t.Fatal("a refused push was listed as sent", err, titles())
	}
	status = http.StatusOK
	if err := m.push(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE instance_health_issues SET state='resolved',resolved_at=?,resolution_note='cleared'`, stamp(now)); err != nil {
		t.Fatal(err)
	}
	if err := m.push(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if err := m.TestPush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := titles()
	if len(got) != 3 || got[0] != "Server disk nearly full" || got[1] != "Cleared: Server disk nearly full" || got[2] != "FireController test alert" {
		t.Fatal(got)
	}
}

func TestPhoneAlertListIsBounded(t *testing.T) {
	store := phoneAlertStore(t)
	now := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	record := func(at time.Time) {
		t.Helper()
		if err := store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			return recordPhoneAlert(ctx, tx, at, PhoneAlert{Title: "a", Priority: "urgent", Body: "b"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() (n int) {
		t.Helper()
		if err := store.DB().QueryRow(`SELECT count(*) FROM phone_alerts`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for range phoneAlertKeep + 5 {
		record(now)
	}
	if n := count(); n != phoneAlertKeep {
		t.Fatal(n)
	}
	if record(now.Add(phoneAlertRetention + time.Hour)); count() != 1 {
		t.Fatal("alerts past 90 days were kept", count())
	}
}

func TestAliveOnlyAfterAFullRoundAndAnAnsweringAddress(t *testing.T) {
	var pings, ready atomic.Int32
	ready.Store(http.StatusOK)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(int(ready.Load())) })
	mux.HandleFunc("POST /ping", func(http.ResponseWriter, *http.Request) { pings.Add(1) })
	receiver := httptest.NewServer(mux)
	defer receiver.Close()
	alive := NewAlive(receiver.URL+"/ping", receiver.URL+"/readyz", receiver.Client())
	alive.pause = time.Millisecond
	store := phoneAlertStore(t)
	var reported []error
	m := New(store, Config{Alive: alive, Report: func(err error) { reported = append(reported, err) }})

	if m.reportAlive(t.Context()); pings.Load() != 0 {
		t.Fatal("told the monitor before a round finished")
	}
	m.checked = true
	if m.reportAlive(t.Context()); pings.Load() != 1 || len(reported) != 0 {
		t.Fatal(pings.Load(), reported)
	}
	ready.Store(http.StatusServiceUnavailable)
	if m.reportAlive(t.Context()); pings.Load() != 1 || len(reported) != 1 {
		t.Fatal("told the monitor while the public address was down", pings.Load(), reported)
	}
}

func TestCheckMarksOnlyAFinishedRound(t *testing.T) {
	store := phoneAlertStore(t)
	m := New(store, Config{DataDir: t.TempDir()})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := m.Check(ctx); err == nil || m.checked {
		t.Fatal("a round that could not finish counted", err)
	}
}

func TestHealthTestPushCooldownReportsAttempt(t *testing.T) {
	started := time.Now()
	monitor := Monitor{config: Config{Pusher: &Pusher{}}, lastTestPush: started}
	err := monitor.TestPush(t.Context())
	var appErr *core.Error
	if !errors.As(err, &appErr) || appErr.Status != 429 || appErr.Code != "rate_limited" ||
		appErr.Message != "A test push was attempted within the last minute. Retry one minute after the previous attempt." {
		t.Fatalf("expected cooldown to describe attempt and retry window, got %v", err)
	}
	if !monitor.lastTestPush.Equal(started) {
		t.Fatal("rate-limited request restarted cooldown")
	}
}

func TestLoadPusherRequiresTopicPath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "push-url")
	for _, topic := range []string{"", "/", "/health-notices", "/ntfy/health-notices"} {
		target := "https://push.example.test" + topic
		if err := os.WriteFile(file, []byte(target+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		pusher, err := LoadPusher(file)
		want := strings.Trim(topic, "/") != ""
		if (err == nil && pusher != nil) != want {
			t.Fatalf("topic path %q: accepted=%t err=%v", topic, pusher != nil, err)
		}
	}
}
