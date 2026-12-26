package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func routeEntryCreate(t *testing.T, f *attemptFixture, key string, request RouteEntryRequest) Receipt {
	t.Helper()
	raw, err := f.e.CreateRouteEntry(t.Context(), f.scope(t, attemptProject, f.writer, false), key, request)
	var r Receipt
	if err != nil || json.Unmarshal(raw, &r) != nil || !validFindingRouteID(r.ID) {
		t.Fatalf("route entry receipt %s %v", raw, err)
	}
	return r
}

// One entry walks the whole route lifecycle through the shared route tools:
// it holds its target PR, lists with routed findings, moves, defers, fixes,
// and is offered to CLI reviews as a known gap.
func TestRouteEntryLifecycleSharesRouteTools(t *testing.T) {
	f, _, evidence := routeFixture(t, 1)
	routed := routeCreate(t, f, evidence, "finding-route", routeRequest(0, 0, 4))
	entry := routeEntryCreate(t, f, "entry", RouteEntryRequest{Title: "Crash recovery misses the rename window", Detail: "Needs a recovery state table.", OriginPullNumber: 2, TargetPullNumber: 4, Reason: "Out of scope for PR 2"})
	if entry.State != "created" || entry.Revision != 1 {
		t.Fatal(entry)
	}
	if replay := routeEntryCreate(t, f, "entry", RouteEntryRequest{Title: "Crash recovery misses the rename window", Detail: "Needs a recovery state table.", OriginPullNumber: 2, TargetPullNumber: 4, Reason: "Out of scope for PR 2"}); replay.ID != entry.ID {
		t.Fatal("replay created a second entry", replay)
	}
	if got, err := routePending(t, f, 4); err != nil || got != 2 {
		t.Fatal("entry does not hold its target", got, err)
	}
	page, err := f.e.ListFindingRoutes(t.Context(), evidenceReadScope(t, f, attemptProject, f.reader), 4, 1, "")
	if err != nil || len(page.Items) != 1 || !page.HasMore {
		t.Fatal(page, err)
	}
	next, err := f.e.ListFindingRoutes(t.Context(), evidenceReadScope(t, f, attemptProject, f.reader), 4, 5, page.Cursor)
	if err != nil || len(next.Items) != 1 {
		t.Fatal(next, err)
	}
	ids := map[string]FindingRouteSummary{page.Items[0].ID: page.Items[0], next.Items[0].ID: next.Items[0]}
	if e := ids[entry.ID]; !e.Entry || e.Title == "" || e.SourceEvidenceID != "" || e.SourcePullNumber != 2 {
		t.Fatal("entry missing from route list", ids)
	}
	if r := ids[routed.ID]; r.Entry || r.SourceEvidenceID != evidence {
		t.Fatal("routed finding missing from route list", ids)
	}

	// Moving to PR 2 (its origin) is refused; moving to PR 6 releases PR 4.
	if _, err := f.e.CreateRouteEntry(t.Context(), f.scope(t, attemptProject, f.writer, false), "move-origin", RouteEntryRequest{RouteID: entry.ID, ExpectedRevision: 1, TargetPullNumber: 2, Reason: "Back"}); err == nil {
		t.Fatal("entry moved onto its origin")
	}
	moved := routeEntryCreate(t, f, "move", RouteEntryRequest{RouteID: entry.ID, ExpectedRevision: 1, TargetPullNumber: 6, Reason: "PR 6 owns recovery"})
	if moved.ID != entry.ID || moved.Revision != 2 {
		t.Fatal(moved)
	}
	if got, err := routePending(t, f, 4); err != nil || got != 1 {
		t.Fatal(got, err)
	}
	routeDecision(t, f, entry.ID, "accept", 2, "accepted")
	if got, err := routePending(t, f, 6); err != nil || got != 1 {
		t.Fatal("accepted entry without fix stopped holding", got, err)
	}
	gaps, err := f.e.KnownRouteGaps(t.Context(), attemptProject, 6, 50)
	if err != nil || len(gaps) != 1 || gaps[0].Title != "Crash recovery misses the rename window" || gaps[0].Status != "open on this PR" {
		t.Fatal(gaps, err)
	}
	gaps, err = f.e.KnownRouteGaps(t.Context(), attemptProject, 2, 50)
	if err != nil || len(gaps) != 1 || gaps[0].Status != "routed to PR #6" {
		t.Fatal("origin PR not told about its entry", gaps, err)
	}
	routeFix(t, f, entry.ID, "fix", 3, "", strings.Repeat("a", 40))
	if got, err := routePending(t, f, 6); err != nil || got != 0 {
		t.Fatal(got, err)
	}
	if _, err := f.e.CreateRouteEntry(t.Context(), f.scope(t, attemptProject, f.writer, false), "move-fixed", RouteEntryRequest{RouteID: entry.ID, ExpectedRevision: 4, TargetPullNumber: 4, Reason: "Again"}); err == nil {
		t.Fatal("fixed entry moved")
	}
	read, err := f.e.ReadRouteEntry(t.Context(), evidenceReadScope(t, f, attemptProject, f.reader), entry.ID)
	if err != nil || read.Revision != 4 || read.FixSHA != strings.Repeat("a", 40) || read.Disposition != "accepted" || read.TargetPullNumber != 6 {
		t.Fatal(read, err)
	}
}

func TestUnassignedRouteEntryStaysVisibleOnItsOrigin(t *testing.T) {
	f, _, _ := routeFixture(t, 1)
	entry := routeEntryCreate(t, f, "backlog", RouteEntryRequest{Unassigned: true, Title: "Closed stdout is unguarded", OriginPullNumber: 2, Reason: "Needs one guard for all commands"})
	err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		count, err := pendingUnassignedSourceRoutes(ctx, tx, attemptProject, 2)
		if err == nil && count != 1 {
			t.Fatal("unassigned entry hidden", count)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	routeDecision(t, f, entry.ID, "defer", 1, "deferred")
	gaps, err := f.e.KnownRouteGaps(t.Context(), attemptProject, 2, 50)
	if err != nil || len(gaps) != 1 || gaps[0].Status != "deferred" {
		t.Fatal(gaps, err)
	}
	// A rejected one is still known, but gives way to work that is still open.
	routeDecision(t, f, entry.ID, "reject", 2, "rejected")
	routeEntryCreate(t, f, "older-open", RouteEntryRequest{Unassigned: true, Title: "Still open", OriginPullNumber: 2, Reason: "Needs a fix"})
	gaps, err = f.e.KnownRouteGaps(t.Context(), attemptProject, 2, 50)
	if err != nil || len(gaps) != 2 || gaps[0].Title != "Still open" || gaps[1].Status != "decided not to fix" {
		t.Fatal(gaps, err)
	}
	if _, err := f.e.CreateRouteEntry(t.Context(), f.scope(t, attemptProject, f.writer, false), "not-enrolled", RouteEntryRequest{Title: "x", TargetPullNumber: 9, Reason: "y"}); err == nil {
		t.Fatal("entry aimed at a PR outside the queue")
	}
}

// Entries show in the browser's routed findings next to routed findings, on
// both their origin and target PR, and in the project-wide attention list.
func TestRouteEntriesShowInRoutedFindingsView(t *testing.T) {
	f, _, _ := routeFixture(t, 1)
	aimed := routeEntryCreate(t, f, "aimed", RouteEntryRequest{Title: "Guard closed stdout", OriginPullNumber: 2, TargetPullNumber: 4, Reason: "PR 4 owns the guard"})
	loose := routeEntryCreate(t, f, "loose", RouteEntryRequest{Unassigned: true, Title: "Crash table", OriginPullNumber: 2, Reason: "No owner yet"})
	scope := evidenceReadScope(t, f, attemptProject, f.reader)
	for pull, want := range map[int64][]string{2: {aimed.ID, loose.ID}, 4: {aimed.ID}, 0: {aimed.ID, loose.ID}} {
		view, err := f.e.ReadRoutedFindings(t.Context(), scope, pull, 20, "")
		if err != nil || view.Counts.Open != int64(len(want)) || len(view.Items) != len(want) {
			t.Fatal(pull, view, err)
		}
		for _, item := range view.Items {
			if item.Kind != "entry" || item.State != "open" || item.Title == "" || len(item.SourcePullNumbers) != 1 || item.SourcePullNumbers[0] != 2 || !slices.Contains(want, item.ID) {
				t.Fatal(pull, item)
			}
		}
	}
}

func TestRouteEntryEscapedDetailRoundTrip(t *testing.T) {
	f, _, _ := routeFixture(t, 1)
	detail := strings.Repeat(">", maxRouteEntryDetail)
	entry := routeEntryCreate(t, f, "escaped", RouteEntryRequest{Title: "Quoted markup", Detail: detail, TargetPullNumber: 4, Reason: "Handle full detail"})
	got, err := f.e.ReadRouteEntry(t.Context(), evidenceReadScope(t, f, attemptProject, f.reader), entry.ID)
	if err != nil || got.Detail != detail {
		t.Fatal("escaped detail", len(got.Detail), err)
	}
	routeDecision(t, f, entry.ID, "decide-escaped", 1, "accepted")
}
