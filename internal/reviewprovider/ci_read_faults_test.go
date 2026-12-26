package reviewprovider

import (
	"context"
	"fmt"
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
		t.Fatal("a live same-cause streak must not be evicted by a larger sweep")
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
