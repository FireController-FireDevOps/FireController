package reviewprovider

import (
	"net/http"
	"net/http/httptest"
	"strconv"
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

// Health is process-wide, even for the default adapter with no quota object.
// It does not create an admission gate or leak one credential's floor.
func TestGitHubCoreLimitDefaultAdapterAndEvidenceBoundaries(t *testing.T) {
	coreLimit.Lock()
	savedSince, savedUntil := coreLimit.since, coreLimit.until
	coreLimit.Unlock()
	t.Cleanup(func() {
		coreLimit.Lock()
		coreLimit.since, coreLimit.until = savedSince, savedUntil
		coreLimit.Unlock()
	})
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name   string
		status int
		mutate func(http.Header)
		want   bool
	}{
		{"primary_403", 403, nil, true},
		{"primary_429", 429, nil, true},
		{"secondary", 429, func(h http.Header) { h.Set("X-RateLimit-Remaining", "12"); h.Set("Retry-After", "60") }, false},
		{"other_resource", 403, func(h http.Header) { h.Set("X-RateLimit-Resource", "graphql") }, false},
		{"missing_resource", 403, func(h http.Header) { h.Del("X-RateLimit-Resource") }, false},
		{"duplicate_resource", 403, func(h http.Header) { h.Add("X-RateLimit-Resource", "core") }, false},
		{"duplicate_remaining", 403, func(h http.Header) { h.Add("X-RateLimit-Remaining", "0") }, false},
		{"duplicate_reset", 403, func(h http.Header) { h.Add("X-RateLimit-Reset", h.Get("X-RateLimit-Reset")) }, false},
		{"missing_reset", 403, func(h http.Header) { h.Del("X-RateLimit-Reset") }, false},
		{"invalid_reset", 403, func(h http.Header) { h.Set("X-RateLimit-Reset", "unknown") }, false},
		{"expired_reset", 403, func(h http.Header) {
			h.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(-10*time.Second).Unix(), 10))
		}, false},
		{"too_far", 403, func(h http.Header) { h.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(48*time.Hour).Unix(), 10)) }, false},
		{"success", 200, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coreLimit.Lock()
			coreLimit.since, coreLimit.until = time.Time{}, time.Time{}
			coreLimit.Unlock()
			h := primaryHeaders(now)
			if tc.mutate != nil {
				tc.mutate(h)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range h {
					w.Header()[k] = v
				}
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			g, err := NewGitHub("credential")
			if err != nil || g.quota != nil {
				t.Fatal("expected default adapter without quota", err)
			}
			g.baseURL, g.httpClient = server.URL, server.Client()
			g.httpClient.Timeout = githubRequestLimit
			for range 2 {
				_, _, status, err := g.requestBytes(t.Context(), http.MethodGet, "/user", nil, nil)
				if err != nil || status != tc.status {
					t.Fatal("default adapter must send both requests", status, err)
				}
			}
			_, until, ok := GitHubCoreLimit(time.Now())
			if ok != tc.want || (ok && !until.Equal(now.Add(65*time.Second))) {
				t.Fatal("unexpected health floor", until, ok)
			}
			if err := NewGitHubQuota().primaryReadGate(time.Now(), http.MethodGet, "/user"); err != nil {
				t.Fatal("health evidence conferred a credential-specific gate", err)
			}
		})
	}
}

func TestGitHubCoreLimitOutOfOrderOverlappingAndSeparateEpisodes(t *testing.T) {
	coreLimit.Lock()
	savedSince, savedUntil := coreLimit.since, coreLimit.until
	coreLimit.since, coreLimit.until = time.Time{}, time.Time{}
	coreLimit.Unlock()
	t.Cleanup(func() {
		coreLimit.Lock()
		coreLimit.since, coreLimit.until = savedSince, savedUntil
		coreLimit.Unlock()
	})
	at := time.Date(2026, 12, 22, 2, 46, 0, 0, time.UTC)
	report := func(observed, reset int) {
		recordCoreLimit(RetryTimingEvidence{State: "proven", ObservedAt: at.Add(time.Duration(observed) * time.Minute), NotBefore: at.Add(time.Duration(reset) * time.Minute)})
	}
	check := func(start, end, now int) {
		t.Helper()
		since, until, ok := GitHubCoreLimit(at.Add(time.Duration(now) * time.Minute))
		if !ok || !since.Equal(at.Add(time.Duration(start)*time.Minute)) || !until.Equal(at.Add(time.Duration(end)*time.Minute)) {
			t.Fatalf("expected episode [%d,%d), got %s .. %s (%v)", start, end, since, until, ok)
		}
	}
	report(4, 21)
	report(1, 20) // An older observation arrives after the newer one.
	check(1, 21, 5)
	report(0, 22) // Earlier start and later reset from another concurrent response.
	check(0, 22, 6)
	// A health read can capture its timestamp before the next episode is
	// recorded, then take the same mutex only after that newer report.
	capturedBefore := at.Add(29 * time.Minute)
	report(30, 40)
	if since, until, ok := GitHubCoreLimit(capturedBefore); ok || !since.IsZero() || !until.IsZero() {
		t.Fatalf("a future episode was reported for an earlier read: %s .. %s (%v)", since, until, ok)
	}
	check(30, 40, 30) // The first refusal is included.
	check(30, 40, 31)
	if since, until, ok := GitHubCoreLimit(at.Add(40 * time.Minute)); ok || !since.IsZero() || !until.IsZero() {
		t.Fatalf("the reset boundary must be excluded: %s .. %s (%v)", since, until, ok)
	}
	report(20, 29) // Delayed evidence from a disjoint older episode.
	check(30, 40, 31)
	report(28, 35) // Delayed but overlaps the latest episode.
	check(28, 40, 32)
	report(40, 50) // Touching is a new episode, not an overlap.
	check(40, 50, 41)
	report(30, 40)
	check(40, 50, 41)
}
