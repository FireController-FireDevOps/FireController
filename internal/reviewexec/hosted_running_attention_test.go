package reviewexec

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// Waits tell a PR's agent to hold its push while a Hosted review runs on the
// current head, and stop saying so once the PR has moved away from it.
func TestWaitsReportAHostedReviewRunningOnTheCurrentHead(t *testing.T) {
	f, a := movedHostedFixture(t)
	mux := http.NewServeMux()
	f.e.Register(mux)
	running := func(query string, optIn bool) bool {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/watch?"+query, nil)
		r.Header.Set("Authorization", "Bearer "+f.reader)
		if optIn {
			r.Header.Set(hostedRunningHeader, "1")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		return strings.Contains(w.Body.String(), `"hosted_review_running":true`)
	}
	record := func(head string) {
		t.Helper()
		var revision int64
		if err := f.store.DB().QueryRow(`SELECT revision FROM review_workspace WHERE project_id=?`, attemptProject).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		pull := projectionPull(2)
		pull.HeadSHA = head
		w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "head-"+head[:7], encoded(reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(revision), RepositoryID: 801, Source: "stored-baseline", ObservedAt: stamp(), Queue: []reviews.PullInput{pull, projectionPull(4)}}))
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if !running("pull_number=2", true) {
		t.Fatal("a running review was not reported")
	}
	if running("pull_number=2", false) || running("pull_number=4", true) || running("", true) {
		t.Fatal("reported without opt-in, for another PR or for the whole project")
	}
	pushed := strings.Repeat("7", 40)
	record(pushed)
	if running("pull_number=2", true) {
		t.Fatal("asked to hold a push for a review the PR already moved away from")
	}
	if _, err := f.e.SettleHostedMoved(t.Context(), a, HostedSupersededReason, a.ExternalID, HostedMove{pushed, "main", "open"}); err != nil {
		t.Fatal(err)
	}
	record(strings.Repeat("a", 40))
	if running("pull_number=2", true) {
		t.Fatal("a settled review still counts as running")
	}
}

// A replacement waits until pushes stop arriving.
func TestHostedHeadQuietCountsFromTheHeadsFirstRecord(t *testing.T) {
	f := newAttemptFixture(t)
	head := strings.Repeat("7", 40)
	seedOpenPull(t, f, attemptProject, 2, head, "main")
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		head string
		now  time.Time
		want bool
	}{{head, first.Add(hostedMovedQuiet - time.Second), false}, {head, first.Add(hostedMovedQuiet), true}, {strings.Repeat("8", 40), first.Add(time.Hour), false}} {
		if got, err := f.e.HostedHeadQuiet(t.Context(), attemptProject, 2, tc.head, tc.now); err != nil || got != tc.want {
			t.Fatalf("%s at %s: %v %v, want %v", tc.head[:7], tc.now, got, err, tc.want)
		}
	}
	other := strings.Repeat("8", 40)
	seedOpenPull(t, f, attemptProject, 2, other, "main")
	if quiet, err := f.e.HostedHeadQuiet(t.Context(), attemptProject, 2, head, first.Add(time.Hour)); err != nil || quiet {
		t.Fatal("superseded head was quiet", quiet, err)
	}
	seedOpenPull(t, f, attemptProject, 2, strings.Repeat("9", 40), "main")
	admissionSQL(t, f, `UPDATE review_pull_versions SET head_sha=? WHERE project_id=? AND number=2 AND version_revision=3`, head, attemptProject)
	admissionSQL(t, f, `UPDATE review_snapshots SET recorded_at='2026-01-01T01:00:00Z' WHERE project_id=? AND revision=3`, attemptProject)
	for minutes, want := range map[int]bool{64: false, 65: true} {
		if quiet, err := f.e.HostedHeadQuiet(t.Context(), attemptProject, 2, head, first.Add(time.Duration(minutes)*time.Minute)); err != nil || quiet != want {
			t.Fatal("restored head", minutes, quiet, err)
		}
	}
}
