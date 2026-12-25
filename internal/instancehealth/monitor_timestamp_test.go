package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestFixedReviewTimestampKeepsUTCNanosecondPrecision(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	query := "SELECT " + fmt.Sprintf(fixedReviewTimestampSQL, "?1")
	for _, tc := range []struct{ input, fixed string }{
		{"2026-05-18T11:45:42Z", "2026-05-18T11:45:42.000000000Z"},
		{"2026-05-18T11:45:42.6Z", "2026-05-18T11:45:42.600000000Z"},
		{"2026-05-18T11:45:42.599999999Z", "2026-05-18T11:45:42.599999999Z"},
	} {
		var got string
		if err := db.QueryRowContext(t.Context(), query, tc.input).Scan(&got); err != nil || got != tc.fixed {
			t.Fatalf("normalize %q: %q, want %q, err %v", tc.input, got, tc.fixed, err)
		}
	}
}

func TestPushTitleRetainsEpisodeIDWithinMaximumBytes(t *testing.T) {
	for _, prefix := range []string{"FireController critical: ", "FireController cleared: "} {
		for _, subject := range []string{strings.Repeat("s", 160), strings.Repeat("\u00e9", 80)} {
			id := "health_issue_" + strings.Repeat("a", 32)
			got := eventPushTitle(prefix, Issue{Kind: "controller_fault", Subject: subject, ID: id})
			if !strings.HasPrefix(got, prefix+"controller_fault:") || !strings.HasSuffix(got, " ("+id+")") || len(got) > pushTitleLimit || !utf8.ValidString(got) {
				t.Fatalf("title lost episode identity or exceeded bound: %q", got)
			}
		}
	}
}

func TestStartupHealthStateSurvivesCanceledInboxWrite(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	then := now.Add(-48 * time.Hour)
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, kind := range []string{"unclean_restart", "controller_fault"} {
			if err := observe(ctx, tx, then, observation{kind: kind, severity: "warning", detail: "ordinary health notice"}, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	monitor := New(store, Config{})
	if err := monitor.reconcileStartupHealth(ctx, now); err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err := monitor.writeInbox(stopped, now, true); !errors.Is(err, ErrScheduledInbox) {
		t.Fatalf("canceled Inbox write = %v", err)
	}
	for _, want := range []struct{ kind, state, severity string }{
		{"unclean_restart", "resolved", "warning"},
		{"controller_fault", "open", "critical"},
	} {
		var state, severity, notified string
		var reminders int
		err := store.DB().QueryRowContext(ctx, `SELECT state,severity,notified_at,reminders
		  FROM instance_health_issues WHERE kind=?`, want.kind).Scan(&state, &severity, &notified, &reminders)
		if err != nil || state != want.state || severity != want.severity || notified != "" || reminders != 0 {
			t.Fatalf("%s: state=%q severity=%q notified=%q reminders=%d err=%v", want.kind, state, severity, notified, reminders, err)
		}
	}
}

func TestInboxWaitReturnsContextCauseBeforeHeldPassFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var m Monitor
		if err := m.acquireInbox(t.Context()); err != nil {
			t.Fatal(err)
		}
		cause := errors.New("test inbox wait deadline")
		ctx, cancel := context.WithTimeoutCause(t.Context(), time.Second, cause)
		defer cancel()
		err := m.deliverInboxFor(ctx, time.Now(), false, branchDelivery)
		if !errors.Is(err, ErrScheduledInbox) || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, cause) {
			t.Fatalf("held inbox admission: %v", err)
		}
		if len(m.inboxGate) != 1 {
			t.Fatal("canceled waiter changed ownership of the held gate")
		}
		<-m.inboxGate
		if err := m.acquireInbox(t.Context()); err != nil {
			t.Fatal("subsequent pass could not acquire the gate", err)
		}
		<-m.inboxGate
	})
}
