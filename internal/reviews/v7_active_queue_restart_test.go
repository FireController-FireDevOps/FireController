package reviews

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestInstalledV7ActiveQueueRebuildMarksOnlyChangedSnapshot(t *testing.T) {
	f := newAPIFixture(t)
	ctx := t.Context()
	a, b, c := samplePull(1, "first"), samplePull(2, "second"), samplePull(3, "third")
	a.State, b.State, c.State = "open", "open", "open"
	f.observe(t, reviewRequest(0, []PullInput{a, b}), "v7-projection-unchanged")
	a.State = "merged"
	f.observe(t, reviewRequest(1, []PullInput{a, b, c}), "v7-projection-changed")
	if err := EnsureActiveQueueProjectionSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}

	// Construct the retained structure at this conversion step: both links
	// have real stored trees, but the second uses different old ranks. No
	// restart marker is inserted by the fixture.
	var unchanged, changed string
	var unchangedPosition, changedOldPosition int
	if err := f.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for rev, target := range map[int]*string{1: &unchanged, 2: &changed} {
			if err := tx.QueryRowContext(ctx, "SELECT snapshot_id FROM review_snapshots WHERE project_id=? AND revision=?", f.project, rev).Scan(target); err != nil {
				return err
			}
		}
		eligible, err := activeQueueProjectionReadPairsSQL(ctx, tx, false)
		if err != nil {
			return err
		}
		prior, _, err := readActiveQueueProjectionVersion(ctx, tx, f.project, unchanged, eligible)
		if err != nil {
			return err
		}
		next, _, err := readActiveQueueProjectionVersion(ctx, tx, f.project, changed, eligible)
		if err != nil {
			return err
		}
		if len(prior) != 2 || len(next) != 2 {
			t.Fatalf("bad retained fixture positions: unchanged=%+v changed=%+v", prior, next)
		}
		unchangedPosition = prior[0].Position
		for i := range next {
			next[i].Position++
		}
		changedOldPosition = next[0].Position
		body, err := json.Marshal(next)
		if err != nil {
			return err
		}
		hash := sha256.Sum256(body)
		old := hex.EncodeToString(hash[:])
		if _, err := tx.ExecContext(ctx, "DELETE FROM review_active_queue_snapshots WHERE project_id=? AND snapshot_id=?", f.project, changed); err != nil {
			return err
		}
		if err := stageActiveQueueTree(ctx, tx, f.project, changed, old, next); err != nil {
			return err
		}
		return rebuildInstalledV7ActiveQueue(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}

	var marker string
	if err := f.store.DB().QueryRow("SELECT value FROM metadata WHERE key=?", v7ActiveQueueRestartPrefix+f.project+":"+changed).Scan(&marker); err != nil || marker != "1" {
		t.Fatalf("changed snapshot marker=%q err=%v", marker, err)
	}
	var unchangedMarked bool
	if err := f.store.DB().QueryRow("SELECT EXISTS(SELECT 1 FROM metadata WHERE key=?)", v7ActiveQueueRestartPrefix+f.project+":"+unchanged).Scan(&unchangedMarked); err != nil || unchangedMarked {
		t.Fatalf("unchanged snapshot marked=%v err=%v", unchangedMarked, err)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.SetPathValue("project_id", f.project)
	req.Header.Set("Authorization", "Bearer "+f.readToken)
	scope, err := f.store.Scope(req, "read")
	if err != nil {
		t.Fatal(err)
	}
	const filter = "reviews.queue.active:v1"
	path := importBase(f) + "/queue/active?limit=1"
	read := func(cursor string) ActiveQueueResponse {
		t.Helper()
		target := path
		if cursor != "" {
			target += "&cursor=" + url.QueryEscape(cursor)
		}
		res := f.call("GET", target, f.readToken, "", nil)
		var response ActiveQueueResponse
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &response) != nil {
			t.Fatalf("active page: %d %s", res.Code, res.Body.String())
		}
		return response
	}
	unchangedCursor := f.store.Cursor(scope, filter, encodePosition(unchanged, unchangedPosition))
	if page := read(unchangedCursor); page.SnapshotID != unchanged || len(page.Items) != 1 || page.Items[0].Number != 2 || page.HasMore {
		t.Fatalf("unchanged retained cursor did not continue: %+v", page)
	}
	changedCursor := f.store.Cursor(scope, filter, encodePosition(changed, changedOldPosition))
	stale := f.call("GET", path+"&cursor="+url.QueryEscape(changedCursor), f.readToken, "", nil)
	if stale.Code != 400 || !strings.Contains(stale.Body.String(), "Restart paging without a cursor") {
		t.Fatalf("changed retained cursor was not restarted: %d %s", stale.Code, stale.Body.String())
	}
	first := read("")
	if first.SnapshotID != changed || len(first.Items) != 1 || first.Items[0].Number != 2 || !first.HasMore || first.Cursor == "" {
		t.Fatalf("rebuilt first page: %+v", first)
	}
	if next := read(first.Cursor); next.SnapshotID != changed || len(next.Items) != 1 || next.Items[0].Number != 3 || next.HasMore {
		t.Fatalf("new counted cursor failed after rebuilding: %+v", next)
	}
}
