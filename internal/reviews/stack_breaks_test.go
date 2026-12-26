package reviews

import (
	"context"
	"database/sql"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestFindStackBreaks(t *testing.T) {
	node := func(number int64, state string) queueNode { return queueNode{number: number, state: state} }
	for _, tc := range []struct {
		name    string
		ordered []queueNode
		parents map[int64]int64
		want    map[int64]stackBreak
	}{
		{"lined up", []queueNode{node(1, "open"), node(2, "open"), node(3, "open")}, map[int64]int64{2: 1, 3: 2}, nil},
		{"based further down", []queueNode{node(1, "open"), node(2, "open"), node(3, "open"), node(9, "open")},
			map[int64]int64{2: 1, 3: 2, 9: 1}, map[int64]stackBreak{9: {base: 1, before: 3}}},
		{"separate stacks between each other", []queueNode{node(1, "open"), node(5, "open"), node(2, "open"), node(6, "open")},
			map[int64]int64{2: 1, 6: 5}, nil},
		{"finished and unconfirmed rows don't count", []queueNode{node(1, "open"), node(7, "merged"), node(8, "unknown"), node(2, "open")},
			map[int64]int64{2: 1}, nil},
		{"placed before its base", []queueNode{node(2, "open"), node(1, "open")}, map[int64]int64{2: 1}, map[int64]stackBreak{2: {base: 1}}},
		{"based on each other", []queueNode{node(1, "open"), node(2, "open")}, map[int64]int64{1: 2, 2: 1},
			map[int64]stackBreak{1: {base: 2}, 2: {base: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := findStackBreaks(tc.ordered, tc.parents); !maps.Equal(got, tc.want) {
				t.Fatalf("breaks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPullsIntoWatchedBranchAreNotStackBreaks(t *testing.T) {
	node := func(number int64, base string) queueNode { return queueNode{number: number, state: "open", base: base} }
	// 45 is develop into main; 300 and 301 are both based on 232's branch.
	ordered := []queueNode{node(45, "main"), node(233, "develop"), node(232, "develop"), node(300, "npm"), node(301, "npm")}
	parents := map[int64]int64{233: 45, 232: 45, 300: 232, 301: 232}
	real := map[int64]stackBreak{301: {base: 232, before: 300}}
	if got := findStackBreaks(ordered, stackParents(ordered, parents, map[string]bool{"main": true, "develop": true})); !maps.Equal(got, real) {
		t.Fatalf("watched develop: breaks = %v, want %v", got, real)
	}
	if got := findStackBreaks(ordered, stackParents(ordered, parents, nil)); len(got) != 2 {
		t.Fatalf("unwatched develop: breaks = %v, want 232 and 301", got)
	}
}

func TestStackBreakMessagesOwnerOncePerBreak(t *testing.T) {
	f := noticeFixture(t, "open")
	pull := func(number int64, head, base string) PullInput {
		p := nativePull(number)
		p.State, p.BaseRef = "open", base
		p.Branches = &PullBranches{HeadRepositoryID: 701, HeadRef: head, DeliveryRef: "main"}
		return p
	}
	pulls := []PullInput{pull(1, "one", "main"), pull(2, "two", "one"), pull(3, "three", "two"), pull(4, "four", "one"), pull(5, "five", "main")}
	f.observe(t, reviewRequest(1, pulls), "stack")
	publish := func(pulls ...PullInput) {
		t.Helper()
		var numbers []int64
		var observed []SourceStatus
		for _, p := range pulls {
			numbers = append(numbers, p.Number)
			observed = append(observed, SourceStatus{Pull: sourcePullForMergeNotice(p)})
		}
		pins := sourcePins(t, f, numbers...)
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := PublishSourceStatus(ctx, tx, core.Scope{ProjectID: f.project, PrincipalID: "service-lifecycle-sync"}, 701, pins, observed)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	publish(pulls...)
	now := time.Now().UTC()
	expect := func(step string, want int) {
		t.Helper()
		now = now.Add(5 * time.Minute)
		if err := NotifyStackBreaks(t.Context(), f.store, now); err != nil {
			t.Fatal(step, err)
		}
		if got := noticeCount(t, f); got != want {
			t.Fatalf("%s: %d messages, want %d", step, got, want)
		}
	}

	expect("first sight", 0)
	expect("nobody owns it", 0)
	if _, err := f.store.DB().Exec(`INSERT INTO review_pr_followers VALUES(?,4,'participant','follow',1,'2026-01-01T00:00:00Z')`, f.project); err != nil {
		t.Fatal(err)
	}
	expect("it has an owner", 1)
	var worker, body string
	if err := f.store.DB().QueryRow(`SELECT recipient_worker_id,body FROM inbox_messages`).Scan(&worker, &body); err != nil {
		t.Fatal(err)
	}
	if worker != "participant" || !strings.Contains(body, "PR #4 isn't lined up") || !strings.Contains(body, "based on PR #1, but PR #3 comes just before it") || !strings.Contains(body, "/pull/4") {
		t.Fatalf("message to %s: %s", worker, body)
	}
	expect("the same break", 1)
	publish(pull(5, "five", "three"))
	expect("another PR joins the stack", 1)
	expect("still the same break", 1)

	publish(pull(4, "four", "five"))
	expect("lined up", 1)
	var stored int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key LIKE 'reviews:stack_breaks:%'`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("%d leftover entries: %v", stored, err)
	}
	publish(pull(4, "four", "one"))
	expect("a passing break", 1)
	publish(pull(4, "four", "five"))
	expect("fixed before the second check", 1)
	publish(pull(4, "four", "one"))
	expect("broken again", 1)
	expect("a new break", 2)
	publish(pull(4, "four", "two"))
	expect("moved to another wrong base", 2)
	expect("that is a new break too", 3)
}
