package reviewprovider

import (
	"testing"
	"time"
)

func TestGitHubCoreLimitKeepsTheEpisodeStartAndLatestReset(t *testing.T) {
	coreLimit.Lock()
	coreLimit.since, coreLimit.until = time.Time{}, time.Time{} // Other tests record far-future limits.
	coreLimit.Unlock()
	at := time.Date(2026, 12, 22, 2, 46, 0, 0, time.UTC)
	recordCoreLimit(RetryTimingEvidence{State: "proven", ObservedAt: at, NotBefore: at.Add(20 * time.Minute)})
	recordCoreLimit(RetryTimingEvidence{State: "proven", ObservedAt: at.Add(time.Minute), NotBefore: at.Add(21 * time.Minute)})
	since, until, ok := GitHubCoreLimit(at.Add(5 * time.Minute))
	if !ok || !since.Equal(at) || !until.Equal(at.Add(21*time.Minute)) {
		t.Fatal(since, until, ok)
	}
	if _, _, ok := GitHubCoreLimit(at.Add(21 * time.Minute)); ok {
		t.Fatal("the limit must end at the reset")
	}
	later := at.Add(time.Hour)
	recordCoreLimit(RetryTimingEvidence{State: "proven", ObservedAt: later, NotBefore: later.Add(10 * time.Minute)})
	if since, _, ok := GitHubCoreLimit(later); !ok || !since.Equal(later) {
		t.Fatal("a new episode starts at its own first refusal", since, ok)
	}
}
