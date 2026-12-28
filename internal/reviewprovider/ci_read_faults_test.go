package reviewprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 23 Dec 2026: every FireMUD PR's required-CI read failed at the attempt stage
// for two hours with nobody told. Faults group by cause, not by PR.
func TestCIReadFaultsGroupRepeatedReaderFaultsByCause(t *testing.T) {
	start := time.Date(2026, 12, 23, 10, 57, 0, 0, time.UTC)
	tracker := newCIReadTracker(start.Add(-time.Hour))
	pull := func(n int64) CITarget {
		return CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: n}
	}
	bad := invalidResponse(false, 200)
	at := start
	for read := 0; read < CIReadFaultStreak; read++ {
		for n := int64(1); n <= 4; n++ {
			tracker.record(pull(n), "attempt", bad, at)
		}
		tracker.record(CITarget{RepositoryID: 9, Repository: "acme/tools", PullNumber: 1}, "attempt", bad, at)
		at = at.Add(3 * time.Minute)
	}
	faults, settled := tracker.faults(at)
	if !settled || len(faults) != 1 {
		t.Fatalf("one cause for five PRs: %+v settled=%v", faults, settled)
	}
	f := faults[0]
	if f.Cause != "ci_provider_invalid_response_attempt" || f.Pulls != 5 || !f.Since.Equal(start) ||
		fmt.Sprint(f.Repositories) != "[acme/game acme/tools]" {
		t.Fatalf("fault %+v", f)
	}

	// A good read clears its PR; the cause clears once no PR still fails.
	for n := int64(1); n <= 4; n++ {
		tracker.record(pull(n), "", nil, at)
	}
	if faults, _ := tracker.faults(at); len(faults) != 1 || faults[0].Pulls != 1 {
		t.Fatalf("one PR still failing: %+v", faults)
	}
	tracker.record(CITarget{RepositoryID: 9, Repository: "acme/tools", PullNumber: 1}, "", nil, at)
	if faults, _ := tracker.faults(at); len(faults) != 0 {
		t.Fatalf("reads work again: %+v", faults)
	}
}

func TestCIReadFaultsStayQuietForShortOrNormalFailures(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newCIReadTracker(now)
	target := CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: 1}

	// Fewer than the streak, then a recovery: quiet, and the count restarts.
	for i := 0; i < CIReadFaultStreak-1; i++ {
		tracker.record(target, "actions", invalidResponse(false, 200), now)
	}
	tracker.record(target, "", nil, now)
	tracker.record(target, "actions", invalidResponse(false, 200), now)
	if faults, settled := tracker.faults(now); len(faults) != 0 || settled {
		t.Fatalf("a failed read that recovered: %+v settled=%v", faults, settled)
	}

	// Waits and GitHub's own trouble are not the reader's fault and neither
	// count nor clear a streak, nor extend its last-read timestamp.
	key := ciReadKey{target.RepositoryID, target.PullNumber}
	prior, ok := tracker.pulls[key]
	if !ok || prior.count != 1 {
		t.Fatalf("expected one existing failure: %+v", prior)
	}
	for _, err := range []error{
		providerError("provider_rate_limited", "limited", 403, 60, false),
		providerError("provider_unavailable", "down", 502, 0, false),
		providerError("provider_not_found", "gone", 404, 0, false),
		providerError("provider_observation_changed", "moved", 0, 0, false),
		&Error{Code: "provider_invalid_response", transport: true},
		&Error{Code: "provider_invalid_response", requestDeadline: true},
		fmt.Errorf("wrapped: %w", context.Canceled),
	} {
		for i := 0; i < CIReadFaultStreak; i++ {
			tracker.record(target, "actions", err, now.Add(time.Minute))
			if got, ok := tracker.pulls[key]; !ok || got != prior {
				t.Fatalf("ignored error %v changed retained streak: %+v want %+v", err, got, prior)
			}
		}
	}
	if faults, _ := tracker.faults(now); len(faults) != 0 {
		t.Fatalf("normal failures: %+v", faults)
	}

	// A change of cause starts a new streak.
	tracker.record(target, "actions", invalidResponse(false, 200), now)
	tracker.record(target, "attempt", invalidResponse(false, 200), now)
	tracker.record(target, "attempt", invalidResponse(false, 200), now)
	if faults, _ := tracker.faults(now); len(faults) != 0 {
		t.Fatalf("mixed causes: %+v", faults)
	}
	tracker.record(target, "attempt", invalidResponse(false, 200), now)
	if faults, _ := tracker.faults(now); len(faults) != 1 || faults[0].Cause != "ci_provider_invalid_response_attempt" {
		t.Fatalf("three in a row: %+v", faults)
	}

	// A PR nobody reads any more drops out.
	if faults, settled := tracker.faults(now.Add(CIReadFaultLive)); len(faults) != 0 || !settled {
		t.Fatalf("stale streak: %+v settled=%v", faults, settled)
	}
}

func TestCIReadFaultsStayBounded(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newCIReadTracker(now)
	for n := int64(1); n <= ciReadFaultPulls+10; n++ {
		tracker.record(CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: n}, "", providerError("provider_unauthorized", "no", 401, 0, false), now.Add(time.Duration(n)*time.Second))
	}
	if len(tracker.pulls) != ciReadFaultPulls {
		t.Fatalf("tracker holds %d PRs", len(tracker.pulls))
	}
	if _, found := tracker.pulls[ciReadKey{7, 1}]; !found {
		t.Fatal("a live PR must retain its streak")
	}
	if _, found := tracker.pulls[ciReadKey{7, ciReadFaultPulls + 1}]; found {
		t.Fatal("an excess PR must not evict a live streak")
	}

	// A new failing PR can replace the oldest once it is stale, even
	// without an intervening call to faults to prune stale entries.
	newTarget := CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: ciReadFaultPulls + 1}
	bad := providerError("provider_unauthorized", "no", 401, 0, false)
	tracker.record(newTarget, "", bad, now.Add(time.Second+CIReadFaultLive))
	if _, found := tracker.pulls[ciReadKey{7, 1}]; found {
		t.Fatal("a stale oldest PR must make way")
	}
	if _, found := tracker.pulls[ciReadKey{7, newTarget.PullNumber}]; !found || len(tracker.pulls) != ciReadFaultPulls {
		t.Fatal("the new PR must occupy the freed slot without growing the tracker")
	}

	// Recovery also makes room immediately.
	tracker.record(CITarget{RepositoryID: 7, PullNumber: 2}, "", nil, now.Add(time.Second+CIReadFaultLive))
	newTarget.PullNumber++
	tracker.record(newTarget, "", bad, now.Add(time.Second+CIReadFaultLive))
	if _, found := tracker.pulls[ciReadKey{7, newTarget.PullNumber}]; !found || len(tracker.pulls) != ciReadFaultPulls {
		t.Fatal("the recovered PR's slot must be available")
	}
}

func TestCIReadFaultsOversizedSweepsRetainLiveStreaks(t *testing.T) {
	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newCIReadTracker(start.Add(-time.Hour))
	bad := providerError("provider_unauthorized", "no", 401, 0, false)
	for sweep := 0; sweep < CIReadFaultStreak; sweep++ {
		at := start.Add(time.Duration(sweep) * 15 * time.Minute)
		for n := int64(1); n <= ciReadFaultPulls+10; n++ {
			tracker.record(CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: n}, "", bad, at.Add(time.Duration(n)*time.Second))
		}
		if len(tracker.pulls) != ciReadFaultPulls {
			t.Fatalf("sweep %d: tracker holds %d PRs", sweep, len(tracker.pulls))
		}
		faults, settled := tracker.faults(at.Add(10 * time.Minute))
		if !settled {
			t.Fatal("tracker should be settled")
		}
		if sweep < CIReadFaultStreak-1 {
			if len(faults) != 0 {
				t.Fatalf("premature diagnostic after sweep %d: %+v", sweep, faults)
			}
		} else if len(faults) != 1 || faults[0].Cause != "ci_provider_unauthorized" ||
			faults[0].Pulls != ciReadFaultPulls || !faults[0].Since.Equal(start.Add(time.Second)) {
			t.Fatalf("missing repeated-fault diagnostic after oversized sweeps: %+v", faults)
		}
	}
}

func TestCIReadFaultsOversizedMixedCauseSweepsRetainCoverage(t *testing.T) {
	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newCIReadTracker(start.Add(-time.Hour))
	bad := invalidResponse(false, 200)
	unauthorized := providerError("provider_unauthorized", "no", 401, 0, false)
	for sweep := 0; sweep < CIReadFaultStreak; sweep++ {
		at := start.Add(time.Duration(sweep) * 15 * time.Minute)
		for n := int64(1); n <= ciReadFaultPulls+10; n++ {
			tracker.record(CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: n}, "attempt", bad, at.Add(time.Duration(n)*time.Second))
		}
		// These distinct causes arrive after an oversized sweep of the first.
		// Additional targets with the same causes must not displace live samples.
		for n := int64(1); n <= 3; n++ {
			tracker.record(CITarget{RepositoryID: 8, Repository: "acme/secret", PullNumber: n}, "", unauthorized, at.Add(9*time.Minute))
			tracker.record(CITarget{RepositoryID: 9, Repository: "acme/tools", PullNumber: n}, "results", bad, at.Add(9*time.Minute))
		}
		if len(tracker.pulls) != ciReadFaultPulls {
			t.Fatalf("sweep %d: tracker holds %d PRs", sweep, len(tracker.pulls))
		}
		faults, settled := tracker.faults(at.Add(10 * time.Minute))
		if !settled {
			t.Fatal("tracker should be settled")
		}
		if sweep < CIReadFaultStreak-1 {
			if len(faults) != 0 {
				t.Fatalf("premature diagnostic after sweep %d: %+v", sweep, faults)
			}
			continue
		}
		if len(faults) != 3 ||
			faults[0].Cause != "ci_provider_invalid_response_attempt" || faults[0].Pulls != ciReadFaultPulls-2 ||
			faults[1].Cause != "ci_provider_invalid_response_results" || faults[1].Pulls != 1 ||
			faults[2].Cause != "ci_provider_unauthorized" || faults[2].Pulls != 1 {
			t.Fatalf("distinct cause starved or repeated streak lost: %+v", faults)
		}
		for _, f := range faults[1:] {
			if !f.Since.Equal(start.Add(9 * time.Minute)) {
				t.Fatalf("new cause's first read was lost: %+v", f)
			}
		}
	}
}

func TestCIReadFaultsNewCauseRetainsConfirmedRedundantCause(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newCIReadTracker(at.Add(-time.Hour))
	bad := invalidResponse(false, 200)
	confirmed := CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: 1}
	for range CIReadFaultStreak {
		tracker.record(confirmed, "attempt", bad, at)
	}
	for n := int64(2); n <= ciReadFaultPulls; n++ {
		tracker.record(CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: n}, "attempt", bad, at.Add(time.Minute))
	}
	tracker.record(CITarget{RepositoryID: 8, Repository: "acme/secret", PullNumber: 1}, "", providerError("provider_unauthorized", "no", 401, 0, false), at.Add(2*time.Minute))
	faults, _ := tracker.faults(at.Add(2 * time.Minute))
	if len(tracker.pulls) != ciReadFaultPulls || len(faults) != 1 ||
		faults[0].Cause != "ci_provider_invalid_response_attempt" || faults[0].Pulls != 1 {
		t.Fatalf("new cause erased the only confirmed streak: %+v", faults)
	}
}

func TestCIReadFaultsOversizedSweepRetainsLiveSample(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newCIReadTracker(now)
	bad := invalidResponse(false, 200)
	for round := 0; round < CIReadFaultStreak; round++ {
		for n := int64(1); n <= ciReadFaultPulls+1; n++ {
			tracker.record(CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: n}, "attempt", bad, now)
			now = now.Add(time.Millisecond)
		}
	}
	faults, _ := tracker.faults(now)
	if len(faults) != 1 || faults[0].Pulls != ciReadFaultPulls || len(tracker.pulls) != ciReadFaultPulls {
		t.Fatalf("oversized sweep erased live evidence: %+v entries=%d", faults, len(tracker.pulls))
	}
	// A new cause must get a sample even if the old cause fills capacity.
	other := CITarget{RepositoryID: 9, Repository: "acme/tools", PullNumber: 1}
	for i := 0; i < CIReadFaultStreak; i++ {
		tracker.record(other, "actions", bad, now)
		now = now.Add(time.Millisecond)
	}
	faults, _ = tracker.faults(now)
	if len(faults) != 2 || faults[0].Cause != "ci_provider_invalid_response_actions" || faults[0].Pulls != 1 ||
		faults[1].Cause != "ci_provider_invalid_response_attempt" || faults[1].Pulls != ciReadFaultPulls-1 {
		t.Fatalf("different cause lost or existing cause erased: %+v", faults)
	}
	tracker.record(other, "", nil, now)
	if faults, _ := tracker.faults(now); len(faults) != 1 || len(tracker.pulls) != ciReadFaultPulls-1 {
		t.Fatalf("recovered sample not cleared: %+v", faults)
	}
}

func TestCIReadFaultsReplaceExpiredBeforeLiveSample(t *testing.T) {
	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newCIReadTracker(start)
	bad := invalidResponse(false, 200)
	for n := int64(1); n <= ciReadFaultPulls; n++ {
		tracker.record(CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: n}, "attempt", bad, start)
	}
	live := CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: 1}
	for n := 1; n < CIReadFaultStreak; n++ {
		tracker.record(live, "attempt", bad, start.Add(time.Minute))
	}
	now := start.Add(CIReadFaultLive)
	newPull := CITarget{RepositoryID: 7, Repository: "acme/game", PullNumber: ciReadFaultPulls + 1}
	for i := 0; i < CIReadFaultStreak; i++ {
		tracker.record(newPull, "attempt", bad, now)
	}
	if len(tracker.pulls) != ciReadFaultPulls {
		t.Fatalf("tracker exceeded cap: %d", len(tracker.pulls))
	}
	if faults, _ := tracker.faults(now); len(faults) != 1 || faults[0].Pulls != 2 || len(tracker.pulls) != 2 {
		t.Fatalf("expired entries not replaced or live streak dropped: %+v entries=%d", faults, len(tracker.pulls))
	}
}

func isolatedCIReadTracker(t *testing.T) *ciReadTracker {
	t.Helper()
	previous := ciReadFaults
	tracker := newCIReadTracker(time.Now())
	ciReadFaults = tracker
	t.Cleanup(func() { ciReadFaults = previous })
	return tracker
}

func trackedCIRead(t *testing.T, tracker *ciReadTracker, target CITarget) (ciReadStreak, bool) {
	t.Helper()
	tracker.Lock()
	defer tracker.Unlock()
	streak, ok := tracker.pulls[ciReadKey{target.RepositoryID, target.PullNumber}]
	return streak, ok
}

func malformedAuthorityForFaultTest(t *testing.T) *GitHub {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/protection") {
			t.Errorf("unexpected request after malformed authority: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"required_status_checks":{"strict":"invalid","contexts":[]}}`)
	}))
	t.Cleanup(server.Close)
	return testGitHub(server, "fixture")
}

func TestCIReadFaultsPreparedCompletionClearsOnceBeforeConsumption(t *testing.T) {
	tracker := isolatedCIReadTracker(t)
	bad := malformedAuthorityForFaultTest(t)
	g, targets, _ := fullCountCohortFixture(t, "")
	for _, target := range targets {
		for range CIReadFaultStreak {
			if _, err := bad.ObserveCIGate(t.Context(), target, "main"); err == nil {
				t.Fatal("malformed ordinary read unexpectedly succeeded")
			}
		}
		if streak, ok := trackedCIRead(t, tracker, target); !ok || streak.count != CIReadFaultStreak {
			t.Fatal("ordinary fault streak not established", streak, ok)
		}
	}
	cohort, err := g.NewCIGateCohort(t.Context(), targets, "main")
	if err != nil {
		t.Fatal(err)
	}
	defer cohort.Close()
	if err = cohort.PrepareBatched(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		if streak, ok := trackedCIRead(t, tracker, target); ok {
			t.Fatal("completed prepared success did not clear fault", streak)
		}
		// A newer actual read after preparation must not be erased by late
		// consumption of the older successful observation.
		if _, err := bad.ObserveCIGate(t.Context(), target, "main"); err == nil {
			t.Fatal("malformed ordinary read unexpectedly succeeded")
		}
	}
	for i, target := range targets {
		before, _ := trackedCIRead(t, tracker, target)
		ctx := t.Context()
		if i == 1 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			cancel()
		}
		observation, err := cohort.ObserveCIGate(ctx, target, "main")
		if i == 0 && (err != nil || observation.State != "satisfied") || i == 1 && err == nil {
			t.Fatal("unexpected cached consumption", observation.State, err)
		}
		after, ok := trackedCIRead(t, tracker, target)
		if !ok || after != before {
			t.Fatal("cached or canceled consumption changed newer fault", before, after)
		}
	}
}

func TestCIReadFaultsPreparedMemberFailureRecordedOnce(t *testing.T) {
	tracker := isolatedCIReadTracker(t)
	g, targets, _ := fullCountCohortFixtureHook(t, "", func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/pulls/7") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"number":"bad"}`)
			return true
		}
		return false
	})
	cohort, err := g.NewCIGateCohort(t.Context(), targets, "main")
	if err != nil {
		t.Fatal(err)
	}
	defer cohort.Close()
	if err = cohort.PrepareBatched(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, ok := trackedCIRead(t, tracker, targets[0])
	if !ok || first.count != 1 || !strings.Contains(first.cause, "_candidate") {
		t.Fatal("actual failed member not recorded exactly once", first, ok)
	}
	if _, ok := trackedCIRead(t, tracker, targets[1]); ok {
		t.Fatal("healthy peer gained fault")
	}
	if _, err := cohort.ObserveCIGate(t.Context(), targets[0], "main"); err == nil {
		t.Fatal("prepared failure lost")
	}
	if after, ok := trackedCIRead(t, tracker, targets[0]); !ok || after != first {
		t.Fatal("prepared failure double counted during consumption", first, after)
	}
	if observation, err := cohort.ObserveCIGate(t.Context(), targets[1], "main"); err != nil || observation.State != "satisfied" {
		t.Fatal("healthy peer lost", observation.State, err)
	}
}

func TestCIReadFaultsUnpreparedSharedAuthorityOnlyConsumedMembers(t *testing.T) {
	tracker := isolatedCIReadTracker(t)
	g := malformedAuthorityForFaultTest(t)
	first := ciObservationTarget()
	second := first
	second.PullNumber++
	cohort, err := g.NewCIGateCohort(t.Context(), []CITarget{first, second}, "main")
	if err != nil {
		t.Fatal(err)
	}
	defer cohort.Close()
	if _, err := cohort.ObserveCIGate(t.Context(), first, "main"); err == nil {
		t.Fatal("expected authority failure")
	}
	before, ok := trackedCIRead(t, tracker, first)
	if !ok || before.count != 1 || before.cause != "ci_provider_invalid_response_authority" {
		t.Fatal("shared initial error bypassed diagnostics", before, ok)
	}
	if _, ok := trackedCIRead(t, tracker, second); ok {
		t.Fatal("unused enrolled member fabricated a read")
	}
	if _, err := cohort.ObserveCIGate(t.Context(), first, "main"); err == nil {
		t.Fatal("repeat accepted")
	}
	if after, ok := trackedCIRead(t, tracker, first); !ok || after != before {
		t.Fatal("repeat changed streak", before, after)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := cohort.ObserveCIGate(ctx, second, "main"); err == nil {
		t.Fatal("canceled member admitted")
	}
	if _, ok := trackedCIRead(t, tracker, second); ok {
		t.Fatal("canceled member fabricated a fault")
	}

	// A new cohort consuming both slots still attributes one completion to
	// each member, even while sharing one actual authority response.
	next, err := g.NewCIGateCohort(t.Context(), []CITarget{first, second}, "main")
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	for _, target := range []CITarget{first, second} {
		if _, err := next.ObserveCIGate(t.Context(), target, "main"); err == nil {
			t.Fatal("expected authority failure")
		}
	}
	for i, target := range []CITarget{first, second} {
		if got, ok := trackedCIRead(t, tracker, target); !ok || got.count != 2-i {
			t.Fatal("wrong per-member attribution", got, ok)
		}
	}
}

func TestCIReadFaultsCanceledPreparationDoesNotInventMemberCompletion(t *testing.T) {
	tracker := isolatedCIReadTracker(t)
	g, targets, calls := fullCountCohortFixture(t, "")
	now := time.Now().UTC()
	before := make([]ciReadStreak, len(targets))
	for i, target := range targets {
		tracker.record(target, "candidate", invalidResponse(false, 200), now)
		before[i], _ = trackedCIRead(t, tracker, target)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rows, err := g.observeCIGateSourceCohort(ctx, targets, "main")
	if err != nil || len(rows) != len(targets) || calls.Load() != 0 {
		t.Fatal("canceled cohort changed physical collection", len(rows), err, calls.Load())
	}
	for i, target := range targets {
		if rows[i].Err == nil {
			t.Fatal("canceled row appeared completed")
		}
		if got, ok := trackedCIRead(t, tracker, target); !ok || got != before[i] {
			t.Fatal("canceled skipped row altered prior diagnostic", before[i], got, ok)
		}
	}
}

// An account-level refusal stops the whole preparation; only the member whose
// actual provider reply caused the stop contributes to the reader fault streak.
func TestCIReadFaultsPreparedAccountFailureOriginRecordedOnce(t *testing.T) {
	for _, origin := range []int{0, 1} {
		t.Run(fmt.Sprint(origin), func(t *testing.T) {
			tracker := isolatedCIReadTracker(t)
			g, targets, _ := fullCountCohortFixtureHook(t, "", func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, fmt.Sprintf("/pulls/%d", 7+origin)) {
					w.WriteHeader(http.StatusForbidden)
					return true
				}
				return false
			})
			peer := targets[1-origin]
			tracker.record(peer, "candidate", invalidResponse(false, http.StatusOK), time.Now())
			peerBefore, _ := trackedCIRead(t, tracker, peer)
			for round := 1; round <= CIReadFaultStreak; round++ {
				c, err := g.NewCIGateCohort(t.Context(), targets, "main")
				if err != nil {
					t.Fatal(err)
				}
				err = c.PrepareBatched(t.Context())
				c.Close()
				if _, ok := err.(*CIBatchAccountFailure); !ok || c.batched != nil {
					t.Fatalf("account refusal did not discard preparation: %v", err)
				}
				streak, ok := trackedCIRead(t, tracker, targets[origin])
				if !ok || streak.count != round || streak.cause != "ci_provider_unauthorized" {
					t.Fatalf("origin should be recorded once per preparation: %+v present=%v", streak, ok)
				}
				if after, ok := trackedCIRead(t, tracker, peer); !ok || after != peerBefore {
					t.Fatalf("untouched peer's fault changed: %+v present=%v", after, ok)
				}
			}
			faults, _ := tracker.faults(time.Now())
			if len(faults) != 1 || faults[0].Cause != "ci_provider_unauthorized" || faults[0].Pulls != 1 {
				t.Fatalf("wrong aggregated reader fault: %+v", faults)
			}
		})
	}
}

// A caller can cancel after the authority read but before the collector
// returns its capacity explanation. Inject the already selected authority at
// this boundary to make that cancellation ordering deterministic.
func TestCIReadFaultsOrdinaryCanceledCapacityKeepsStreak(t *testing.T) {
	tracker := isolatedCIReadTracker(t)
	target := ciObservationTarget()
	authority := RequiredCheckAuthority{Repository: target.Repository, Branch: target.BaseRef, State: "complete", ObservedAt: time.Now(), Checks: make([]RequiredCheck, 129)}
	for i := range authority.Checks {
		authority.Checks[i] = RequiredCheck{Context: fmt.Sprintf("check-%03d", i), AppID: 10}
	}
	g := malformedAuthorityForFaultTest(t)
	for range CIReadFaultStreak {
		if _, err := g.ObserveCIGate(t.Context(), target, target.BaseRef); err == nil {
			t.Fatal("expected genuine ordinary authority fault")
		}
	}
	before, ok := trackedCIRead(t, tracker, target)
	if !ok || before.count != CIReadFaultStreak {
		t.Fatalf("ordinary fault streak missing: %+v present=%v", before, ok)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out, err := g.observeCIWithInitialAuthority(ctx, target, target.BaseRef, &authority, authority.ObservedAt)
	if err != nil || out.State != "unproven" || out.Reason != "ci_required_context_capacity" {
		t.Fatalf("unexpected canceled capacity result: %+v error=%v", out, err)
	}
	if after, ok := trackedCIRead(t, tracker, target); !ok || after != before {
		t.Fatalf("canceled capacity result erased genuine fault: %+v present=%v", after, ok)
	}
	out, err = g.observeCIWithInitialAuthority(t.Context(), target, target.BaseRef, &authority, authority.ObservedAt)
	if err != nil || out.Reason != "ci_required_context_capacity" {
		t.Fatalf("unexpected completed capacity result: %+v error=%v", out, err)
	}
	if after, ok := trackedCIRead(t, tracker, target); ok {
		t.Fatalf("completed nil-error result did not clear fault: %+v", after)
	}
}

// Both earlier-base comparison phases can originate an account refusal. A
// prepared cohort is discarded, but the actual 403 still owns one diagnostic
// sample; its canceled peer must neither be counted nor erased.
func TestCIReadFaultsPreviousBaseAccountFailureOriginRecordedOnce(t *testing.T) {
	for _, final := range []bool{false, true} {
		t.Run(fmt.Sprintf("final=%t", final), func(t *testing.T) {
			tracker := isolatedCIReadTracker(t)
			sameMergeContents.Lock()
			clear(sameMergeContents.known)
			sameMergeContents.Unlock()
			var branches, compares, after atomic.Int32
			var refused atomic.Bool
			newLive := strings.Repeat("7", 40)
			g, targets, _ := fullCountCohortFixtureHook(t, "same_merge_content", func(w http.ResponseWriter, r *http.Request) bool {
				if refused.Load() {
					after.Add(1)
				}
				if r.URL.Path == candidateBranchPath && final && branches.Add(1) > 2 {
					_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]any{"sha": newLive}})
					return true
				}
				if path, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/compare/"); ok {
					n := compares.Add(1)
					if !final || n > 2 {
						refused.Store(true)
						w.WriteHeader(http.StatusForbidden)
						return true
					}
					base, _, _ := strings.Cut(path, "...")
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "ahead", "ahead_by": 1, "behind_by": 0,
						"base_commit":       map[string]any{"sha": base, "commit": map[string]any{"tree": map[string]any{"sha": strings.Repeat("1", 40)}}},
						"merge_base_commit": map[string]any{"sha": base}})
					return true
				}
				return false
			})
			tracker.record(targets[1], "candidate", invalidResponse(false, http.StatusOK), time.Now())
			peerBefore, _ := trackedCIRead(t, tracker, targets[1])
			batch, err := g.NewCIGateCohort(t.Context(), targets, "main")
			if err != nil {
				t.Fatal(err)
			}
			defer batch.Close()
			err = batch.PrepareBatched(t.Context())
			if _, ok := err.(*CIBatchAccountFailure); !ok || batch.batched != nil || !refused.Load() || after.Load() != 0 {
				t.Fatalf("comparison refusal did not discard preparation: %v compared=%d branches=%d later=%d", err, compares.Load(), branches.Load(), after.Load())
			}
			streak, ok := trackedCIRead(t, tracker, targets[0])
			if !ok || streak.count != 1 || streak.cause != "ci_provider_unauthorized" {
				t.Fatalf("origin should be recorded once: %+v present=%v", streak, ok)
			}
			if peer, ok := trackedCIRead(t, tracker, targets[1]); !ok || peer != peerBefore {
				t.Fatalf("untouched peer's fault changed: %+v present=%v", peer, ok)
			}
		})
	}
}

// Both prepared inventory phases collect real provider reads before the
// per-member reader sees its result. A 403 must retain exactly the origin's
// diagnostic and must not erase a peer's previously observed fault.
func TestCIReadFaultsInventoryPrefetchAccountFailureOriginRecordedOnce(t *testing.T) {
	for _, final := range []bool{false, true} {
		for _, origin := range []int{0, 1} {
			t.Run(fmt.Sprintf("final=%t/origin=%d", final, origin), func(t *testing.T) {
				tracker := isolatedCIReadTracker(t)
				var checks, after atomic.Int32
				var refused atomic.Bool
				failAt := int32(1 + origin)
				if final {
					failAt += 2
				}
				g, targets, _ := fullCountCohortFixtureHook(t, "", func(w http.ResponseWriter, r *http.Request) bool {
					if refused.Load() {
						after.Add(1)
					}
					if strings.HasSuffix(r.URL.Path, "/check-runs") && checks.Add(1) == failAt {
						refused.Store(true)
						w.WriteHeader(http.StatusForbidden)
						return true
					}
					return false
				})
				peer := targets[1-origin]
				tracker.record(peer, "candidate", invalidResponse(false, http.StatusOK), time.Now())
				peerBefore, _ := trackedCIRead(t, tracker, peer)
				batch, err := g.NewCIGateCohort(t.Context(), targets, "main")
				if err != nil {
					t.Fatal(err)
				}
				defer batch.Close()
				err = batch.PrepareBatched(t.Context())
				if _, ok := err.(*CIBatchAccountFailure); !ok || batch.batched != nil || !refused.Load() || after.Load() != 0 {
					t.Fatalf("inventory refusal did not discard preparation: %v checks=%d later=%d", err, checks.Load(), after.Load())
				}
				streak, ok := trackedCIRead(t, tracker, targets[origin])
				if !ok || streak.count != 1 || streak.cause != "ci_provider_unauthorized" {
					t.Fatalf("inventory origin should be recorded once: %+v present=%v", streak, ok)
				}
				if got, ok := trackedCIRead(t, tracker, peer); !ok || got != peerBefore {
					t.Fatalf("untouched peer's fault changed: %+v present=%v", got, ok)
				}
			})
		}
	}
}

// The transport can finish receiving a classified provider response just
// before cancellation becomes visible to the cohort. Return that response
// after cancellation deterministically, rather than racing network delivery.
func TestCIReadFaultsDirectResponseSurvivesLateCallerCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, suffix, stage string
		failAt, origin      int
	}{
		{"initial-authority", "/protection", "authority", 1, 0},
		{"initial-candidate-first", "/pulls/7", "candidate", 1, 0},
		{"initial-candidate-first-peer", "/pulls/8", "candidate", 1, 1},
		{"initial-candidate-before", candidateBranchPath, "candidate", 1, 0},
		{"initial-candidate-object", "/git/commits/" + candidateMerge, "candidate", 1, 0},
		{"initial-candidate-after", candidateBranchPath, "candidate", 2, 0},
		{"initial-candidate-close", "/pulls/7", "candidate", 2, 0},
		{"final-candidate-first", "/pulls/7", "candidate_recheck", 3, 0},
		{"final-candidate-before", candidateBranchPath, "candidate_recheck", 3, 0},
		{"final-candidate-after", candidateBranchPath, "candidate_recheck", 4, 0},
		{"final-candidate-close", "/pulls/7", "candidate_recheck", 4, 0},
		{"body", "/check-runs", "merge_results", 2, 1},
		{"final-authority", "/protection", "authority_recheck", 3, 1},
		{"final-results", "/check-runs", "results_recheck", 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := isolatedCIReadTracker(t)
			g, targets, _ := fullCountCohortFixture(t, "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			original := g.httpClient.Transport
			if original == nil {
				original = http.DefaultTransport
			}
			var calls, after atomic.Int32
			var refused atomic.Bool
			g.httpClient.Transport = ciRoundTripper(func(r *http.Request) (*http.Response, error) {
				if refused.Load() {
					after.Add(1)
				}
				if strings.HasSuffix(r.URL.Path, tc.suffix) {
					if calls.Add(1) == int32(tc.failAt) {
						refused.Store(true)
						// The completed refusal is still returned, despite the outer
						// collector's cancellation now being observable.
						cancel()
						return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
					}
				}
				return original.RoundTrip(r)
			})
			peer := targets[1-tc.origin]
			tracker.record(peer, "candidate", invalidResponse(false, http.StatusOK), time.Now())
			peerBefore, _ := trackedCIRead(t, tracker, peer)
			rows, err := g.observeCIGateSourceCohort(ctx, targets, "main")
			if err != nil || len(rows) != 2 || !refused.Load() || after.Load() != 0 {
				t.Fatalf("direct refusal not settled: %v rows=%d calls=%d after=%d", err, len(rows), calls.Load(), after.Load())
			}
			if err := rows[tc.origin].Err; !hasCode(err, "provider_unauthorized") || CICollectionStage(err) != tc.stage {
				t.Fatalf("original response lost: %v stage=%q want=%q", err, CICollectionStage(err), tc.stage)
			}
			streak, ok := trackedCIRead(t, tracker, targets[tc.origin])
			if !ok || streak.count != 1 || streak.cause != "ci_provider_unauthorized" {
				t.Fatalf("direct origin should be recorded once: %+v present=%v", streak, ok)
			}
			if after, ok := trackedCIRead(t, tracker, peer); !ok || after != peerBefore {
				t.Fatalf("canceled peer's prior fault changed: %+v present=%v", after, ok)
			}
		})
	}
}

// Two actual candidate faults may complete in one preparation before an
// account refusal cancels it. Keep both classified outcomes and neither
// fabricate nor erase a peer that never completed.
func TestCIReadFaultsCompletedCandidateBeforePeerRefusal(t *testing.T) {
	for _, final := range []bool{false, true} {
		t.Run(fmt.Sprintf("final=%t", final), func(t *testing.T) {
			tracker := isolatedCIReadTracker(t)
			failAt := int32(1)
			stage := "candidate"
			if final {
				failAt = 3
				stage = "candidate_recheck"
			}
			for round := 1; round <= CIReadFaultStreak; round++ {
				var first, second atomic.Int32
				g, targets, _ := fullCountCohortFixtureHook(t, "", func(w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/pulls/7") && first.Add(1) == failAt {
						// Parsed JSON, but not a valid candidate witness.
						fmt.Fprint(w, `{"number":7}`)
						return true
					}
					if strings.HasSuffix(r.URL.Path, "/pulls/8") && second.Add(1) == failAt {
						w.WriteHeader(http.StatusForbidden)
						return true
					}
					return false
				})
				batch, err := g.NewCIGateCohort(t.Context(), targets, "main")
				if err != nil {
					t.Fatal(err)
				}
				err = batch.PrepareBatched(t.Context())
				batch.Close()
				if _, ok := err.(*CIBatchAccountFailure); !ok || batch.batched != nil {
					t.Fatalf("account failure did not discard preparation: %v", err)
				}
				for i, want := range []string{"ci_provider_invalid_response_" + stage, "ci_provider_unauthorized"} {
					got, ok := trackedCIRead(t, tracker, targets[i])
					if !ok || got.count != round || got.cause != want {
						t.Fatalf("member %d completed cause %s lost: %+v present=%v", i, want, got, ok)
					}
				}
			}
			faults, _ := tracker.faults(time.Now())
			if len(faults) != 2 {
				t.Fatalf("both completed faults must reach the independent streak: %+v", faults)
			}
		})
	}
}

// Prepared inventories can finish with a bad response even before there is
// an account stop. A later cancellation must not hide either member's fault.
func TestCIReadFaultsCanceledInventory(t *testing.T) {
	for _, trial := range []string{"shared", "member", "before-refusal"} {
		t.Run(trial, func(t *testing.T) {
			tracker := isolatedCIReadTracker(t)
			g, targets, _ := fullCountCohortFixture(t, "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := targets[0]
			tracker.record(first, "candidate", invalidResponse(false, http.StatusOK), time.Now())
			before, _ := trackedCIRead(t, tracker, first)
			original := g.httpClient.Transport
			if original == nil {
				original = http.DefaultTransport
			}
			var checks atomic.Int32
			g.httpClient.Transport = ciRoundTripper(func(r *http.Request) (*http.Response, error) {
				reply := func(status int, data string, closeBody context.CancelFunc) *http.Response {
					return &http.Response{StatusCode: status, Header: make(http.Header), Request: r,
						Body: cancelAfterReadBody{strings.NewReader(data), closeBody}}
				}
				if trial == "before-refusal" && strings.HasSuffix(r.URL.Path, "/check-runs") {
					if checks.Add(1) == 1 {
						return reply(http.StatusOK, "{}", func() {}), nil
					}
					return reply(http.StatusForbidden, "", func() {}), nil
				}
				if trial != "before-refusal" && r.URL.Path == "/graphql" {
					if trial == "shared" {
						return reply(http.StatusOK, "{}", cancel), nil
					}
					data, _ := json.Marshal(suiteBatchEnvelope(suiteBatchNode(candidateMerge, 1), nil))
					return reply(http.StatusOK, string(data), cancel), nil
				}
				return original.RoundTrip(r)
			})
			batch, err := g.NewCIGateCohort(ctx, targets, "main")
			if err != nil {
				t.Fatal(err)
			}
			defer batch.Close()
			if err := batch.PrepareBatched(ctx); err == nil || batch.batched != nil {
				t.Fatalf("cancelled preparation retained results: %v", err)
			}
			for i, target := range targets {
				got, ok := trackedCIRead(t, tracker, target)
				switch {
				case trial == "member" && i == 0:
					if !ok || got != before {
						t.Errorf("changed cancelled peer: %+v", got)
					}
				case trial == "shared" && i == 1:
					if ok {
						t.Errorf("duplicated shared failure: %+v", got)
					}
				default:
					want := "ci_provider_invalid_response_merge_results"
					if trial == "before-refusal" && i == 1 {
						want = "ci_provider_unauthorized"
					}
					if !ok || got.count != 1 || got.cause != want {
						t.Errorf("member %d wanted %s once, got %+v", i, want, got)
					}
				}
			}
		})
	}
}
