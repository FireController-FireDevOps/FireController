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
	if _, err := store.DB().Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<202)
 INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
 resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 SELECT 'issue-'||i,'controller_fault',printf('fault-%03d',i),'warning','open',?1,?1,1,'Test','','',?1,0,'','','' FROM n`, stamp(now)); err != nil {
		t.Fatal(err)
	}
	var cursor map[string]string
	for pass, want := range []int{200, 2, 200} {
		scan := newIssueScan(cursor)
		check := finding{kind: "controller_fault", ok: true, keep: map[string]bool{}}
		if err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
			open, err := scan.open(ctx, tx, check.kind)
			if err != nil {
				return err
			}
			if len(open) != want {
				t.Fatalf("pass %d: checked %d, want %d", pass, len(open), want)
			}
			for _, i := range open {
				if i.Subject != "fault-201" {
					check.keep[i.Subject] = true
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return scan.reconcile(ctx, tx, now, []finding{check})
		}); err != nil {
			t.Fatal(err)
		}
		cursor = scan.after
		var cleared int
		if err := store.DB().QueryRow("SELECT count(*) FROM instance_health_issues WHERE state='resolved'").Scan(&cleared); err != nil || cleared != min(pass, 1) {
			t.Fatalf("pass %d cleared %d: %v", pass, cleared, err)
		}
	}
	var cleared string
	if err := store.DB().QueryRow("SELECT group_concat(subject) FROM instance_health_issues WHERE state='resolved'").Scan(&cleared); err != nil || cleared != "fault-201" {
		t.Fatal(cleared, err)
	}
}
