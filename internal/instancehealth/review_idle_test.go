package instancehealth

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestReviewIdleObservationOwnerAndEpisode(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	facts := reviewIdleFacts{
		known: true, project: "project_one", projectName: "FireController", head: strings.Repeat("a", 40),
		owner: "worker_one", repository: 10, pull: 42, actionableSince: now.Add(-time.Hour),
		undecided: 1, missingFix: 3, incomingDebt: 2, currentRequiredCIFailed: true,
	}
	first, evaluated := reviewIdleObservation(now, facts)
	if !evaluated || first == nil || first.project != facts.project || first.recipient != facts.owner ||
		!strings.Contains(first.detail, "decide findings (1); record outstanding fixes (3); handle incoming findings (2); address failing required CI.") ||
		!strings.HasSuffix(first.detail, " Oldest item outstanding since 9 Dec 11:00 UTC.") {
		t.Fatalf("qualified exact owner did not receive one combined observation with counts and onset: %+v, %v", first, evaluated)
	}
	// A restack or retarget moves the head but leaves the same items
	// outstanding: it is the same episode, not a new one with a new clock.
	restacked := facts
	restacked.head = strings.Repeat("b", 40)
	if moved, _ := reviewIdleObservation(now, restacked); moved == nil || moved.subject != first.subject {
		t.Fatalf("a head change reopened the wait as a new episode: %+v vs %+v", moved, first)
	}
	facts.owner = "worker_two"
	second, evaluated := reviewIdleObservation(now, facts)
	if !evaluated || second == nil || second.subject == first.subject || second.recipient != facts.owner {
		t.Fatalf("new owner did not receive an independently scoped episode: %+v, %v", second, evaluated)
	}
	facts.ownerAssignedAt = now.Add(-time.Minute)
	if got, known := reviewIdleObservation(now, facts); !known || got != nil {
		t.Fatalf("new role assignment started with an old inactivity clock: %+v, %v", got, known)
	}
	facts.ownerAssignedAt = time.Time{}
	if got, known := reviewIdleObservation(now, facts); !known || got == nil {
		t.Fatalf("outstanding work stopped reminding without being done: %+v, %v", got, known)
	}
	facts.known = false
	if got, known := reviewIdleObservation(now, facts); known || got != nil {
		t.Fatalf("unknown facts must not assert absence or send a notice: %+v, %v", got, known)
	}
}

func TestReviewIdleObservationEligibility(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	base := reviewIdleFacts{
		known: true, project: "project_one", head: strings.Repeat("a", 40), owner: "worker_one",
		repository: 10, pull: 42, actionableSince: now.Add(-time.Hour), currentRequiredCIFailed: true,
	}
	for _, tc := range []struct {
		name string
		edit func(*reviewIdleFacts)
		want bool
	}{
		{"proved current required failure", func(_ *reviewIdleFacts) {}, true},
		{"no vote or proven failed check", func(f *reviewIdleFacts) { f.currentRequiredCIFailed = false }, false},
		{"draft without review debt", func(f *reviewIdleFacts) { f.draft = true }, false},
		{"closed without review debt", func(f *reviewIdleFacts) { f.closed = true }, false},
		{"paused with debt", func(f *reviewIdleFacts) { f.paused, f.missingFix = true, 1 }, false},
		{"draft with debt", func(f *reviewIdleFacts) { f.draft, f.missingFix = true, 1 }, true},
		{"no owner: recorded unowned for stuck work", func(f *reviewIdleFacts) { f.owner = "" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := base
			tc.edit(&facts)
			got, known := reviewIdleObservation(now, facts)
			if !known || (got != nil) != tc.want {
				t.Fatalf("got %+v, known=%v, want notice %v", got, known, tc.want)
			}
		})
	}
}

// A hand-off is not progress. Following, routing, replying and requesting
// reviews all refresh the owner's following row; none of that may restart the
// wait while the same items stay outstanding (Ben, 20 Dec 2026).
func TestReviewIdleHandoffDoesNotRestartTheClock(t *testing.T) {
	store := fixturestore.Open(t, filepath.Join(t.TempDir(), "data"), "review-idle-owner", reviews.EnsureSchema, inbox.EnsureSchema)
	tx, err := store.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, statement := range []string{
		"INSERT INTO projects VALUES('one','First',201,'example/first'),('two','Second',202,'example/second')",
		"INSERT INTO workers VALUES('one','owner','Owner'),('two','owner','Other Owner')",
		"INSERT INTO review_pr_followers VALUES('one',42,'owner','auto',1,'2026-12-09T08:00:00Z'),('one',43,'owner','follow',1,'2026-12-09T09:00:00Z'),('two',42,'owner','auto',1,'2026-12-09T10:00:00Z')",
		"INSERT INTO project_roles VALUES('one','review-queue-owner','owner',1,'principal','2026-12-09T08:30:00Z')",
	} {
		if _, err = tx.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	first, known, err := readReviewIdleOwnerAssignment(t.Context(), tx, "one", 42, "owner")
	if err != nil || !known || !first.Equal(parse("2026-12-09T08:30:00Z")) {
		t.Fatalf("exact owner assignment = %v (%v, %v)", first, known, err)
	}
	second, known, err := readReviewIdleOwnerAssignment(t.Context(), tx, "two", 42, "owner")
	if err != nil || !known || !second.IsZero() {
		t.Fatalf("a followed PR without the queue role must not move the clock: %v (%v, %v)", second, known, err)
	}
	roleOnly, known, err := readReviewIdleOwnerAssignment(t.Context(), tx, "one", 44, "owner")
	if err != nil || !known || !roleOnly.Equal(first) {
		t.Fatalf("role-only assignment = %v (%v, %v)", roleOnly, known, err)
	}
	// The owner hands the work on: its following row is refreshed, the
	// assignment time and therefore the clock are not.
	if _, err = tx.ExecContext(t.Context(), "UPDATE review_pr_followers SET updated_at='2026-12-09T11:59:00Z' WHERE project_id='one' AND pull_number=42"); err != nil {
		t.Fatal(err)
	}
	handedOff, known, err := readReviewIdleOwnerAssignment(t.Context(), tx, "one", 42, "owner")
	if err != nil || !known || !handedOff.Equal(first) {
		t.Fatalf("owner activity moved the wait clock: %v (%v, %v)", handedOff, known, err)
	}
}
