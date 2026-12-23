package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// Ported from main: a grant or a freed slot retires round notices that the
// new state contradicts, measured against the lane's actual occupancy.
func TestRoundGrantRestoresAttentionWhenOccupancyHadFilledLimit(t *testing.T) {
	f := roundFixture(t)
	ctx := t.Context()
	if err := inbox.EnsureSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	const follower = "round-follower"
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO workers(project_id,id,name) VALUES(?,?,?)`, attemptProject, follower, "Follower"); err != nil {
			return err
		}
		return reviews.AutoFollow(ctx, tx, core.Scope{ProjectID: attemptProject, WorkerID: follower}, 2)
	})
	roundGrant(t, f, 2, "cli", 0, 0, 2, "initial")
	receipt := f.enqueue(t, attemptProject, "occupying-work", "cli", 2, 1)
	roundGrant(t, f, 2, "cli", 1, 0, 1, "lower")
	pending := func(want string, total int) {
		t.Helper()
		var body string
		q := `SELECT m.body FROM inbox_messages m JOIN inbox_attention a ON a.project_id=m.project_id AND a.message_id=m.id
		 WHERE m.project_id=? AND m.recipient_worker_id=? AND a.pull_number=2 AND a.lane='cli' AND a.kind='rounds' AND a.inactive=0`
		if err := f.store.DB().QueryRow(q, attemptProject, follower).Scan(&body); err != nil || !strings.Contains(body, want) {
			t.Fatalf("pending round notice %q, expected %q: %v", body, want, err)
		}
		if n := attemptCount(t, f.store, `SELECT count(*) FROM inbox_attention WHERE pull_number=2 AND lane='cli' AND kind='rounds'`); n != total {
			t.Fatalf("retained round notice count %d, want %d", n, total)
		}
		if n := attemptCount(t, f.store, `SELECT count(*) FROM inbox_attention WHERE pull_number=2 AND lane='cli' AND kind='rounds' AND inactive=0`); n != 1 {
			t.Fatalf("active round notice count %d, want 1", n)
		}
	}
	pending("limit was lowered to 1 total with 1 taken", 1)
	roundGrant(t, f, 2, "cli", 2, 0, 2, "restore")
	pending("lane was reopened, with a limit of 2 total with 1 taken", 2)
	roundGrant(t, f, 2, "cli", 2, 0, 2, "restore") // exact replay
	pending("lane was reopened", 2)
	roundGrant(t, f, 2, "cli", 3, 0, 2, "unchanged-with-room")
	pending("lane was reopened", 2)

	roundGrant(t, f, 2, "cli", 4, 0, 3, "raise-with-room")
	if n := attemptCount(t, f.store, "SELECT count(*) FROM inbox_attention WHERE pull_number=2 AND lane='cli' AND kind='rounds' AND inactive=0"); n != 0 {
		t.Fatalf("obsolete reopening attention remained pending: %d", n)
	}
	if n := attemptCount(t, f.store, "SELECT count(*) FROM inbox_attention WHERE pull_number=2 AND lane='cli' AND kind='rounds'"); n != 2 {
		t.Fatalf("silent grant changed notice history: %d", n)
	}

	roundGrant(t, f, 2, "cli", 5, 0, 1, "lower-again")
	rev := int64(6)
	if _, err := f.e.ConfigureRoundControl(ctx, f.scope(t, attemptProject, f.admin, true), "close-occupied", 2, "cli", RoundControlRequest{ExpectedRevision: &rev, Action: "close"}); err != nil {
		t.Fatal(err)
	}
	pending("lane was closed", 4)
	roundGrant(t, f, 2, "cli", 7, 0, 1, "clear-explicit-closure")
	if current := roundRead(t, f, 2, "cli"); current.Closed || current.Maximum != 1 || current.Used != 0 || roundPendingCount(t, f, 2, "cli") != 1 || roundHasCapacity(current, 1) {
		t.Fatalf("clearing explicit closure incorrectly opened a slot: %+v", current)
	}
	if n := attemptCount(t, f.store, `SELECT count(*) FROM inbox_attention WHERE pull_number=2 AND lane='cli' AND kind='rounds' AND inactive=0`); n != 0 {
		t.Fatalf("obsolete closure attention remained pending: %d", n)
	}
	if n := attemptCount(t, f.store, `SELECT count(*) FROM inbox_attention WHERE pull_number=2 AND lane='cli' AND kind='rounds'`); n != 4 {
		t.Fatalf("closure retirement changed history or invented a notice: %d", n)
	}
	if got := roundOperation(t, f, receipt.ID); got.State != "queued" {
		t.Fatalf("attention publication disturbed occupying request: %s", got.State)
	}
}
func TestRoundGrantRetiresObsoleteAttentionAcrossRecipients(t *testing.T) {
	for _, tc := range []struct {
		name           string
		changeFollower bool
		maximum        int64
	}{
		{"release before silent grant", false, 2},
		{"release before silent unchanged grant", false, 1},
		{"replacement goes to latest follower", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := roundFixture(t)
			ctx := t.Context()
			if err := inbox.EnsureSchema(ctx, f.store); err != nil {
				t.Fatal(err)
			}
			follow := func(worker string) {
				t.Helper()
				roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
					if _, err := tx.ExecContext(ctx, `INSERT INTO workers(project_id,id,name) VALUES(?,?,?)`, attemptProject, worker, worker); err != nil {
						return err
					}
					return reviews.AutoFollow(ctx, tx, core.Scope{ProjectID: attemptProject, WorkerID: worker}, 2)
				})
			}
			const first, second = "round-first", "round-second"
			follow(first)
			roundGrant(t, f, 2, "cli", 0, 0, 2, "initial")
			receipt := f.enqueue(t, attemptProject, "occupying-work", "cli", 2, 1)
			roundBind(t, f, receipt.ID)
			a := f.start(t, attemptProject, receipt)
			count := func(worker string, inactive int) int {
				t.Helper()
				var n int
				err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM inbox_attention a
					JOIN inbox_messages m ON m.project_id=a.project_id AND m.id=a.message_id
					WHERE a.project_id=? AND a.pull_number=2 AND a.kind='rounds' AND a.lane='cli'
					AND m.recipient_worker_id=? AND a.inactive=?`, attemptProject, worker, inactive).Scan(&n)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			roundGrant(t, f, 2, "cli", 1, 0, 1, "lower")
			if count(first, 0) != 1 {
				t.Fatal("expected original stop notice")
			}
			if tc.changeFollower {
				follow(second)
			} else if _, err := f.e.Advance(ctx, attemptProject, a.ID, a.Revision, "failed", "local_failure", ""); err != nil {
				t.Fatal(err)
			}
			roundGrant(t, f, 2, "cli", 2, 0, tc.maximum, "restore")
			if count(first, 0) != 0 || count(first, 1) != 1 {
				t.Fatal("original stop notice should be retained but inactive")
			}
			if n := count(second, 0); tc.changeFollower != (n == 1) {
				t.Fatalf("replacement count for the latest follower: %d", n)
			}
			wantTotal := 1
			if tc.changeFollower {
				wantTotal = 2
			}
			if n := attemptCount(t, f.store, `SELECT count(*) FROM inbox_attention WHERE pull_number=2 AND lane='cli' AND kind='rounds'`); n != wantTotal {
				t.Fatalf("notice history count %d, want %d", n, wantTotal)
			}
		})
	}
}
