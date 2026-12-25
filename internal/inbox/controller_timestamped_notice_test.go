package inbox_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestControllerTimestampedNoticeEvidenceCommitsOnceOrRollsBack(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	scope := core.Scope{ProjectID: f.a, PrincipalID: "service-named-ci-watch"}
	stamp := core.ReceiptTimestamp(time.Now())
	var id string
	write := func(key string, after error) error {
		return f.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			id, err = inbox.PublishNewControllerMessageAt(ctx, tx, scope, key, f.recipient, "Synthetic exact job completed", stamp)
			if err != nil {
				return err
			}
			return after
		})
	}
	rollback := errors.New("synthetic post-notification abort")
	if err := write("named-ci-watch:rollback", rollback); !errors.Is(err, rollback) || id == "" {
		t.Fatalf("fixture failed to reach rollback after publication: id=%q err=%v", id, err)
	}
	var msgCount, eventCount int
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM inbox_messages WHERE id=?),(SELECT count(*) FROM events WHERE resource_id=?)`, id, id).Scan(&msgCount, &eventCount); err != nil || msgCount != 0 || eventCount != 0 {
		t.Fatalf("notice/event escaped rollback: %d %d %v", msgCount, eventCount, err)
	}
	if err := write("named-ci-watch:success", nil); err != nil || id == "" {
		t.Fatalf("notice not published: %v", err)
	}
	firstID := id
	var messageAt, eventAt string
	if err := f.store.DB().QueryRow(`SELECT m.created_at,e.created_at FROM inbox_messages m JOIN events e ON e.project_id=m.project_id AND e.resource_id=m.id AND e.event_type='message.sent' WHERE m.id=?`, firstID).Scan(&messageAt, &eventAt); err != nil || messageAt != stamp || eventAt != stamp {
		t.Fatalf("timestamp witness changed: %q %q %v", messageAt, eventAt, err)
	}
	if err := write("named-ci-watch:success", nil); err == nil {
		t.Fatal("pre-existing notification stood in for atomic first settlement")
	}
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events WHERE resource_id=? AND event_type='message.sent'`, firstID).Scan(&eventCount); err != nil || eventCount != 1 {
		t.Fatalf("notice emitted more than one event: %d %v", eventCount, err)
	}
}
