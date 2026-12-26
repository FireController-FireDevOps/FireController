package instancehealth

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestHealthReconcileFindsClearedSubjectBeyondFirstTwoHundred(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := store.DB().Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<201)
 INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
 resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 SELECT 'issue-'||i,'controller_fault',printf('fault-%03d',i),'warning','open',?1,?1,1,'Test','','',?1,0,'','','' FROM n`, stamp(now)); err != nil {
		t.Fatal(err)
	}
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return reconcile(ctx, tx, now, []finding{{kind: "controller_fault", ok: true, resolveOnly: map[string]bool{"fault-201": true}}})
	}); err != nil {
		t.Fatal(err)
	}
	var cleared string
	if err := store.DB().QueryRow("SELECT group_concat(subject) FROM instance_health_issues WHERE state='resolved'").Scan(&cleared); err != nil || cleared != "fault-201" {
		t.Fatal(cleared, err)
	}
}
