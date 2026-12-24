package search

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestStaleRankedOwnerPagesAdvanceWithoutSkippingCurrentMatches(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 3; i++ {
		f.note("one", "platypus")
	}
	f.must(f.index.follow(t.Context()))
	var counts Counts
	terms, _ := parseQuery("platypus")
	hits, err := f.index.find(t.Context(), "project_one", match(terms), "note", 0, 3, &counts)
	f.must(err)
	stale, second, first := hits[0].owner, hits[1].owner, hits[2].owner
	before := f.search("one", "platypus", "&kind=note&limit=1")
	if len(before.Items) != 1 || before.Items[0].ID != stale {
		t.Fatalf("fixture rank: %+v", before)
	}
	f.write("PATCH", "project_one/notes/"+stale, map[string]any{"expected_revision": 1, "body": "changed"})
	page := f.search("one", "platypus", "&kind=note&limit=1")
	if len(page.Items) != 1 || page.Items[0].ID != second || !page.HasMore || page.Cursor == before.Cursor || page.Counts.Note != 3 {
		t.Fatalf("stale owner not replaced: %+v", page)
	}
	next := f.search("one", "platypus", "&kind=note&limit=1&cursor="+url.QueryEscape(page.Cursor))
	if len(next.Items) != 1 || next.Items[0].ID != first || next.HasMore {
		t.Fatalf("unexamined rank skipped: %+v", next)
	}
}
func TestStaleRankLookaheadBoundStillAdvances(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < staleLookahead+3; i++ {
		f.note("one", "platypus")
	}
	f.must(f.index.follow(t.Context()))
	var counts Counts
	terms, _ := parseQuery("platypus")
	hits, err := f.index.find(t.Context(), "project_one", match(terms), "note", 0, staleLookahead+3, &counts)
	f.must(err)
	survivor := hits[len(hits)-1].owner
	for _, hit := range hits[:len(hits)-1] {
		f.write("PATCH", "project_one/notes/"+hit.owner, map[string]any{"expected_revision": 1, "body": "changed"})
	}
	got := f.search("one", "platypus", "&kind=note&limit=1")
	if len(got.Items) != 0 || !got.HasMore || got.Cursor == "" {
		t.Fatalf("bounded page: %+v", got)
	}
	next := f.search("one", "platypus", "&kind=note&limit=1&cursor="+url.QueryEscape(got.Cursor))
	if len(next.Items) != 1 || next.Items[0].ID != survivor || next.HasMore || next.Counts.Note != int64(len(hits)) {
		t.Fatalf("bounded continuation: %+v", next)
	}
}

func TestRankContinuationRefusesChangedIndexWithoutSkipping(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 3; i++ {
		f.note("one", "platypus")
	}
	f.must(f.index.follow(t.Context()))
	before := f.search("one", "platypus", "&kind=note&limit=1")
	if len(before.Items) != 1 || !before.HasMore {
		t.Fatalf("fixture page: %+v", before)
	}
	stale := before.Items[0].ID
	f.write("PATCH", "project_one/notes/"+stale, map[string]any{"expected_revision": 1, "body": "changed"})
	page := f.search("one", "platypus", "&kind=note&limit=1")
	if len(page.Items) != 1 || !page.HasMore || page.Items[0].ID == stale {
		t.Fatalf("fixture stale rank: %+v", page)
	}
	rest := "&kind=note&limit=1&cursor=" + url.QueryEscape(page.Cursor)
	// A different project's committed index update must not invalidate this page.
	f.note("two", "platypus")
	// Following would also consume the pending project-one edit. First prove
	// the still-unmodified ranking can page, then apply both events.
	next := f.search("one", "platypus", rest)
	if len(next.Items) != 1 || next.HasMore || next.Items[0].ID == page.Items[0].ID {
		t.Fatalf("unchanged ranking did not page: %+v", next)
	}
	survivor := next.Items[0].ID
	f.must(f.index.follow(t.Context()))
	changed := f.call("GET", "project_one/search?q=platypus"+rest, readerToken("one"), nil)
	if changed.Code != http.StatusConflict || !strings.Contains(changed.Body.String(), "search_cursor_changed") ||
		!strings.Contains(changed.Body.String(), "Restart the search") {
		t.Fatalf("changed index silently skipped current match: %d %s", changed.Code, changed.Body)
	}
	// Restart reaches both actual current matches; a no-op compare/follow and
	// a change to an unrelated project's table preserve its continuation.
	restarted := f.search("one", "platypus", "&kind=note&limit=1")
	if len(restarted.Items) != 1 || !restarted.HasMore || restarted.Counts.Note != 2 {
		t.Fatalf("restart: %+v", restarted)
	}
	newRest := "&kind=note&limit=1&cursor=" + url.QueryEscape(restarted.Cursor)
	f.note("two", "platypus more")
	f.must(f.index.follow(t.Context()))
	f.must(f.index.follow(t.Context()))
	f.must(f.index.compare(t.Context()))
	// A failed write cannot publish a new revision on its own.
	aborted := errors.New("abort index update")
	if err := f.index.write(t.Context(), func(tx *sql.Tx) error {
		if err := writeRankRevisions(t.Context(), tx, map[string]bool{"project_one": true}); err != nil {
			return err
		}
		return aborted
	}); !errors.Is(err, aborted) {
		t.Fatalf("expected aborted index transaction: %v", err)
	}
	last := f.search("one", "platypus", newRest)
	if len(last.Items) != 1 || last.HasMore || last.Items[0].ID == restarted.Items[0].ID ||
		last.Items[0].ID != survivor && restarted.Items[0].ID != survivor {
		t.Fatalf("unchanged project ranking did not page: %+v", last)
	}
	// A reopened file is a different cursor generation, even if its retained
	// rank projection is identical.
	f.index.close()
	f.must(f.index.open(t.Context()))
	reopened := f.call("GET", "project_one/search?q=platypus"+newRest, readerToken("one"), nil)
	if reopened.Code != http.StatusConflict || !strings.Contains(reopened.Body.String(), "search_cursor_changed") {
		t.Fatalf("reopened generation accepted old cursor: %d %s", reopened.Code, reopened.Body)
	}
	// Capture a valid scope before revocation, as if revocation raced the
	// admitted HTTP request; Search itself must still authorize the stale read.
	request := httptest.NewRequest("GET", "/api/v1/projects/project_one/search", nil)
	request.SetPathValue("project_id", "project_one")
	request.Header.Set("Authorization", "Bearer "+readerToken("one"))
	request.Header.Set("X-FC-Instance", f.store.InstanceID())
	request.Header.Set("X-FC-Worker", "worker_one")
	scope, err := f.store.Scope(request, "read")
	f.must(err)
	_, err = f.store.DB().Exec("UPDATE grants SET can_read=0 WHERE credential_id='credential_one' AND project_id='project_one'")
	f.must(err)
	_, err = f.index.Search(t.Context(), scope, "platypus", "note", 1, restarted.Cursor)
	if err == nil || strings.Contains(err.Error(), "Restart the search") {
		t.Fatalf("admitted stale cursor bypassed current authorization: %v", err)
	}
	refused := f.call("GET", "project_one/search?q=platypus"+newRest, readerToken("one"), nil)
	if refused.Code != http.StatusForbidden || strings.Contains(refused.Body.String(), "search_cursor_changed") {
		t.Fatalf("stale cursor revealed index state after access ended: %d %s", refused.Code, refused.Body)
	}
}
