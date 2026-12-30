package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestBranchNoticeDeliveryReservesOneAndIsolatesReceiptFailure(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	at := stamp(now.Add(-time.Hour))
	seed := func(id, kind, subject, state, resolved, pushed string) {
		t.Helper()
		if _, err := store.DB().Exec(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
 resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES(?,?,?,'critical',?,?,?,1,'ordinary fixture',?,'','',0,'',?,'')`, id, kind, subject, state, at, at, resolved, pushed); err != nil {
			t.Fatal(err)
		}
	}
	for i := byte('a'); i <= 'x'; i++ {
		seed("a"+string(i), "disk_low", string(i), "open", "", "")
	}
	seed("z1", branchCIKind, "project old-first", "resolved", stamp(now.Add(-3*time.Minute)), at)
	seed("z2", branchCIKind, "project old-second", "resolved", stamp(now.Add(-2*time.Minute)), at)
	if _, err := store.DB().Exec(`CREATE TRIGGER fixture_reject_only_receipt BEFORE UPDATE OF clear_pushed_at ON instance_health_issues WHEN OLD.id='z1'
 BEGIN SELECT RAISE(ABORT,'fixture receipt refused'); END`); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: NewPusher(receiver.URL, receiver.Client())})
	if err := m.push(ctx, now); !errors.Is(err, ErrBranchPushReceipt) {
		t.Fatalf("accepted push receipt failure not preserved: %v", err)
	}
	mu.Lock()
	first := append([]string(nil), sent...)
	sent = nil
	mu.Unlock()
	if len(first) != 20 || !strings.Contains(first[0], "Issue z1.") {
		t.Fatalf("first page did not reserve first clearance and retain remaining budget: %v", first)
	}
	receipt := func(id, column string) string {
		t.Helper()
		var value string
		if err := store.DB().QueryRow("SELECT "+column+" FROM instance_health_issues WHERE id=?", id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if receipt("z1", "clear_pushed_at") != "" || receipt("aa", "last_push_at") == "" {
		t.Fatal("failed receipt was synthesized or independent receipt was lost")
	}
	if err := m.push(ctx, now); !errors.Is(err, ErrBranchPushReceipt) {
		t.Fatalf("could not report still-unrecorded transport on a later pass: %v", err)
	}
	mu.Lock()
	second := append([]string(nil), sent...)
	mu.Unlock()
	if len(second) == 0 || !strings.Contains(second[0], "Issue z2.") || receipt("z2", "clear_pushed_at") == "" {
		t.Fatalf("failed first clearance starved the next reservation: %v", second)
	}
}

func TestBranchNoticeDeliveryHoldsUnknownAndRetiredOpeningsOnly(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects(id,name,github_repository_id,repository) VALUES('current','Current',1,'example/current'),('unknown','Unknown',2,'example/unknown'),('archived','Archived',3,'example/archived')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_watched_branches(project_id,branches_json,revision,actor_id,updated_at)
 VALUES('current','["main"]',1,'fixture',?),('unknown','not recorded',1,'fixture',?),('archived','["main"]',1,'fixture',?)`, stamp(now), stamp(now), stamp(now)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_archives(project_id,archived_at,actor_id) VALUES('archived',?,'fixture')`, stamp(now)); err != nil {
			return err
		}
		for _, row := range [][3]string{{"a", branchCIKind, "unknown main"}, {"b", branchCIKind, "current removed"}, {"c", branchCIKind, "archived main"}, {"d", branchCIKind, "current main"}, {"e", "disk_low", "ordinary"}} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
 resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES(?,?,?,'critical','open',?,?,1,'fixture','','','',0,'','','')`, row[0], row[1], row[2], stamp(now), stamp(now)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			if strings.Contains(string(body), " Issue "+id+" opened") {
				mu.Lock()
				sent = append(sent, id)
				mu.Unlock()
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: NewPusher(receiver.URL, receiver.Client())})
	if err := m.push(ctx, now); err == nil || !strings.Contains(err.Error(), "Stored watched branches are unavailable.") {
		t.Fatalf("unreadable watch error was not preserved: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(sent, []string{"d", "e"}) {
		t.Fatalf("misdirected or starved notices: %v", sent)
	}
}
