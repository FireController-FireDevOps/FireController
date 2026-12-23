package search

import (
	"net/url"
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
