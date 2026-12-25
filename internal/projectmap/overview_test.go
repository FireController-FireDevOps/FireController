package projectmap_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
)

func TestOverviewShowsPlacedEntries(t *testing.T) {
	f := setup(t)
	overview := func() (out projectmap.Overview) {
		t.Helper()
		w := f.call("GET", "/api/v1/projects/"+f.project+"/map/overview", f.reader, "", nil)
		expect(t, w, 200)
		decode(t, w, &out)
		return out
	}
	place := func(placement, title string, position int64, states ...string) projectmap.Editable {
		out := projectmap.Editable{Kind: "workstream", Title: title, Placement: placement, Position: position, Phases: []projectmap.Phase{}, Links: []projectmap.Link{}}
		for i, state := range states {
			out.Phases = append(out.Phases, projectmap.Phase{ID: string(rune('a' + i)), Name: "Step", State: state})
		}
		return out
	}
	if got := overview(); got.Goal != nil || len(got.Areas) != 0 || got.UpdatedAt != "" || got.Pulls != nil {
		t.Fatalf("an empty page has content: %+v", got)
	}
	f.create("section", projectmap.Editable{Kind: "section", Title: "About", Phases: []projectmap.Phase{}, Links: []projectmap.Link{}})
	f.create("second", place("area", "Second", 2, "not started", "partly built", "proven", "finished"))
	f.create("first", place("area", "First", 1))
	f.create("piece", place("piece", "Piece", 0, "done", "now: joining up", "next", "later"))
	goal := f.create("goal", place("goal", "Goal", 0, "done: passes a local run", "now"))
	got := overview()
	if got.Goal == nil || got.Goal.ID != goal.ID || len(got.Areas) != 2 || got.Areas[0].Title != "First" || len(got.Pieces) != 1 || got.UpdatedAt != got.Goal.UpdatedAt {
		t.Fatalf("overview %+v", got)
	}
	var below projectmap.Page[projectmap.Entry]
	w := f.call("GET", "/api/v1/projects/"+f.project+"/map/editorial", f.reader, "", nil)
	expect(t, w, 200)
	decode(t, w, &below)
	if len(below.Items) != 1 || below.Items[0].Title != "About" {
		t.Fatalf("the entries below the top: %+v", below.Items)
	}
	for name, bad := range map[string]projectmap.Editable{
		"a second goal":        place("goal", "Other", 0),
		"an unknown place":     place("banner", "Other", 0),
		"an area's own words":  place("area", "Other", 0, "done"),
		"a goal's own words":   place("goal", "Other", 0, "proven"),
		"a note without words": place("piece", "Other", 0, "now: "),
		"a placed section":     {Kind: "section", Title: "Other", Placement: "goal", Phases: []projectmap.Phase{}, Links: []projectmap.Link{}},
	} {
		if w := f.call("POST", f.base(), f.token, "bad "+name, bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s answered %d", name, w.Code)
		}
	}
	change := func(rev int64, changes map[string]any) {
		t.Helper()
		expect(t, f.call("PATCH", f.base()+"/"+goal.ID, f.token, "change-"+string(rune('0'+rev)), map[string]any{"expected_revision": rev, "changes": changes}), 200)
	}
	change(1, map[string]any{"placement": ""})
	if got := overview(); got.Goal != nil {
		t.Fatal("clearing the placement kept the goal")
	}
	change(2, map[string]any{"placement": "goal", "state": "Draft"})
	if got := overview(); got.Goal == nil || got.Goal.State != "Draft" {
		t.Fatal("the goal didn't come back")
	}
	if err := f.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestPullCountsNeverWait(t *testing.T) {
	var clock atomic.Int64
	start := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return start.Add(time.Duration(clock.Load())) }
	asked, answer := make(chan struct{}), make(chan error)
	counts := projectmap.NewPullCountsAt(func(context.Context, string, time.Time) (int64, projectmap.Pulls, error) {
		asked <- struct{}{}
		return 7, projectmap.Pulls{Merged: 3}, <-answer
	}, now)
	// until opens the page again and again, as a browser would.
	until := func(what string, done func(*projectmap.Pulls) bool) {
		t.Helper()
		for range 400 {
			if done(counts("owner/one", 7)) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal(what)
	}
	asks := func(*projectmap.Pulls) bool {
		select {
		case <-asked:
			return true
		default:
			return false
		}
	}
	if counts("owner/one", 7) != nil {
		t.Fatal("counts before GitHub answered")
	}
	until("GitHub is never asked", asks)
	answer <- nil
	until("the answer never shows", func(got *projectmap.Pulls) bool {
		return got != nil && got.Merged == 3 && got.CountedAt == "2026-12-25T00:00:00Z"
	})
	if counts("owner/one", 8) != nil {
		t.Fatal("counts of another repository under the same name")
	}
	clock.Store(int64(2 * time.Hour))
	if counts("owner/one", 7) == nil {
		t.Fatal("old counts went away while asking again")
	}
	until("old counts are never asked for again", asks)
	answer <- errors.New("away")
	if counts("owner/one", 7) == nil {
		t.Fatal("an outage emptied the page")
	}
	clock.Store(int64(30 * time.Hour))
	if counts("owner/one", 7) != nil {
		t.Fatal("day-old counts are still shown")
	}
	until("a failed read is never tried again", func(got *projectmap.Pulls) bool {
		clock.Add(int64(time.Hour))
		return asks(got)
	})
	answer <- nil
	until("the counts never come back", func(got *projectmap.Pulls) bool { return got != nil })
}
