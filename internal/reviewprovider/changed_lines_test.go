package reviewprovider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Unique fixture selectors permit repeated independent regression runs.
var changedLinesTestSequence atomic.Uint64

func changedLinesTestRepository(name string) string {
	return fmt.Sprintf("owner/%s-%d", name, changedLinesTestSequence.Add(1))
}

func TestChangedLinesCountsOnceAndRefusesACutList(t *testing.T) {
	repo := changedLinesTestRepository("changed-lines")
	from, to, cut, gone, slow := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	// A request the client gave up on can still be in the handler.
	var mu sync.Mutex
	calls := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := r.URL.Path[strings.LastIndex(r.URL.Path, ".")+1:]
		mu.Lock()
		calls[target]++
		mu.Unlock()
		switch target {
		case to:
			_, _ = w.Write([]byte(`{"status":"ahead","merge_base_commit":{"sha":"` + from + `"},"files":[{"additions":7,"deletions":2},{"additions":1,"deletions":0}]}`))
		case cut:
			_, _ = w.Write([]byte(`{"merge_base_commit":{"sha":"` + strings.Repeat("a", 40) + `"},"files":[` + strings.TrimSuffix(strings.Repeat(`{"additions":1,"deletions":0},`, 300), ",") + `]}`))
		case slow:
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer s.Close()
	g := testGitHub(s, "synthetic-secret")
	for range 2 {
		if lines, err := g.ChangedLines(t.Context(), repo, from, to); err != nil || lines != 10 {
			t.Fatal(lines, err)
		}
		for _, target := range []string{cut, gone} {
			if _, err := g.ChangedLines(t.Context(), repo, from, target); err == nil {
				t.Fatal("an unusable comparison was counted", target)
			}
		}
	}
	if lines, err := g.ChangedLines(t.Context(), repo, from, from); err != nil || lines != 0 {
		t.Fatal(lines, err)
	}
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		if _, err := g.ChangedLines(ctx, repo, from, slow); err == nil {
			t.Fatal("a comparison that never answered was counted")
		}
		cancel()
	}
	mu.Lock()
	defer mu.Unlock()
	if calls[to] != 1 || calls[cut] != 1 || calls[gone] != 1 || calls[slow] != 1 {
		t.Fatal("a comparison was asked for again", calls)
	}
}

func TestChangedLinesRequiresCompleteCounts(t *testing.T) {
	for name, files := range map[string]string{
		"missing-added":   `[{"deletions":1}]`,
		"missing-removed": `[{"additions":2}]`,
		"negative":        `[{"additions":1001,"deletions":-1001}]`,
		"overflow":        `[{"additions":9223372036854775807,"deletions":0},{"additions":0,"deletions":1}]`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"merge_base_commit":{"sha":"` + strings.Repeat("a", 40) + `"},"files":` + files + `}`))
			}))
			defer server.Close()
			g := testGitHub(server, "synthetic-secret")
			if n, err := g.ChangedLines(t.Context(), changedLinesTestRepository(name), strings.Repeat("a", 40), strings.Repeat("b", 40)); err == nil {
				t.Fatalf("unusable total %d accepted", n)
			}
		})
	}
}

func TestChangedLinesAdmissionPreservesRetryMarkerAtCapacity(t *testing.T) {
	memo := newChangedLinesMemo()
	repo := changedLinesTestRepository("full-comparison-memo")
	from, failed, newTarget := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	var failedCalls, newCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, failed) {
			failedCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		newCalls.Add(1)
		_, _ = w.Write([]byte(`{"merge_base_commit":{"sha":"` + strings.Repeat("a", 40) + `"},"files":[{"additions":1,"deletions":2}]}`))
	}))
	defer server.Close()
	g := testGitHub(server, "synthetic-secret")
	if _, err := memo.compare(t.Context(), g, repo, from, failed); err == nil {
		t.Fatal("failed comparison was counted")
	}
	memo.mu.Lock()
	for n := range changedLinesCapacity - 1 {
		memo.lines[fmt.Sprintf("completed-%d", n)] = int64(n)
	}
	memo.mu.Unlock()
	if n, err := memo.compare(t.Context(), g, repo, from, newTarget); err != nil || n != 3 {
		t.Fatal("full memo with completed entries refused a new comparison", n, err)
	}
	if _, err := memo.compare(t.Context(), g, repo, from, failed); err == nil {
		t.Fatal("failed comparison was counted")
	}
	if failedCalls.Load() != 1 || newCalls.Load() != 1 {
		t.Fatal("live retry marker was evicted", failedCalls.Load(), newCalls.Load())
	}
}

func TestChangedLinesAdmissionRefusesFullLiveMarkersAndReclaimsExpired(t *testing.T) {
	memo := newChangedLinesMemo()
	now := time.Unix(1700000000, 0)
	clock := func() time.Time { return now }
	for n := range changedLinesCapacity {
		memo.asked[fmt.Sprintf("failed-%d", n)] = changedLinesAttempt{askedAt: now.Add(-changedLinesRetry + time.Second)}
	}
	if _, _, admitted := memo.admit("new", clock); admitted || len(memo.asked) != changedLinesCapacity {
		t.Fatal("full recent failure markers did not refuse admission")
	}
	if _, _, admitted := memo.admit("failed-0", clock); admitted {
		t.Fatal("recent failure marker was dropped at capacity")
	}
	// A request exactly at the end of the retry window can be evicted;
	// a different request still within its window must be retained.
	memo.asked["failed-0"] = changedLinesAttempt{askedAt: now.Add(-changedLinesRetry)}
	if _, _, admitted := memo.admit("new", clock); !admitted || len(memo.asked) != changedLinesCapacity {
		t.Fatal("expired failure slot was not reclaimed")
	}
	if _, _, admitted := memo.admit("failed-1", clock); admitted {
		t.Fatal("unexpired marker was evicted")
	}
	memo.finish("new", 7, true)
	if n, cached, admitted := memo.admit("new", clock); n != 7 || !cached || admitted {
		t.Fatal("successful completion did not transfer its reserved slot", n, cached, admitted)
	}
	if len(memo.asked)+len(memo.lines) != changedLinesCapacity {
		t.Fatal("completion did not preserve the capacity bound")
	}
}

func TestChangedLinesAdmissionKeepsAgedInflightMarkers(t *testing.T) {
	memo := newChangedLinesMemo()
	now := time.Unix(1700000000, 0)
	clock := func() time.Time { return now }
	for n := range changedLinesCapacity {
		if _, _, admitted := memo.admit(fmt.Sprintf("slow-%d", n), func() time.Time { return now.Add(-2 * changedLinesRetry) }); !admitted {
			t.Fatal("fixture admission failed", n)
		}
	}
	if _, _, admitted := memo.admit("new", clock); admitted {
		t.Fatal("evicted an in-flight comparison past the retry interval")
	}
	if _, _, admitted := memo.admit("slow-0", clock); admitted {
		t.Fatal("duplicated an aged in-flight comparison")
	}
	memo.finish("slow-0", 0, false)
	if _, _, admitted := memo.admit("new", clock); !admitted {
		t.Fatal("a completed expired failure did not release a slot")
	}
	if _, _, admitted := memo.admit("slow-1", clock); admitted || len(memo.asked) != changedLinesCapacity {
		t.Fatal("another active comparison was lost or the capacity bound grew")
	}
}

func TestChangedLinesAdmissionKeepsInflightUnderConcurrentCapacityPressure(t *testing.T) {
	memo := newChangedLinesMemo()
	repo := changedLinesTestRepository("inflight-memo-pressure")
	from, active, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	entered, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	var activeCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, active) && activeCalls.Add(1) == 1 {
			close(entered)
			<-release
		}
		_, _ = w.Write([]byte(`{"merge_base_commit":{"sha":"` + strings.Repeat("a", 40) + `"},"files":[{"additions":1,"deletions":2}]}`))
	}))
	defer server.Close()
	defer released.Do(func() { close(release) })
	g := testGitHub(server, "synthetic-secret")
	type result struct {
		n   int64
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := memo.compare(t.Context(), g, repo, from, active)
		done <- result{n, err}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("fixture comparison did not start")
	}
	memo.mu.Lock()
	for n := range changedLinesCapacity - 1 {
		memo.lines[fmt.Sprintf("completed-%d", n)] = int64(n)
	}
	memo.mu.Unlock()
	if n, err := memo.compare(t.Context(), g, repo, from, other); err != nil || n != 3 {
		t.Fatal("capacity with completed results refused other comparison", n, err)
	}
	if n, err := memo.compare(t.Context(), g, repo, from, active); err == nil {
		t.Fatal("in-flight comparison was duplicated", n)
	}
	released.Do(func() { close(release) })
	select {
	case got := <-done:
		if got.err != nil || got.n != 3 {
			t.Fatal("original comparison did not finish", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("original comparison did not return")
	}
	if n, err := memo.compare(t.Context(), g, repo, from, active); err != nil || n != 3 {
		t.Fatal("original comparison was not cached", n, err)
	}
	if activeCalls.Load() != 1 || len(memo.asked)+len(memo.lines) != changedLinesCapacity {
		t.Fatal("duplicate provider calls or capacity bound violated", activeCalls.Load(), len(memo.asked)+len(memo.lines))
	}
}

func TestChangedLinesIsolatesAdapterTotalsAndRetryMarkers(t *testing.T) {
	repo := changedLinesTestRepository("credential-bound-comparison")
	from, first, second := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	var allowedCalls, refusedCalls atomic.Int64
	transport := ciRoundTripper(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, `{"merge_base_commit":{"sha":"`+strings.Repeat("a", 40)+`"},"files":[{"additions":7,"deletions":3}]}`
		switch r.Header.Get("Authorization") {
		case "Bearer synthetic-allowed":
			allowedCalls.Add(1)
		case "Bearer synthetic-refused":
			refusedCalls.Add(1)
			status, body = http.StatusNotFound, `{}`
		default:
			t.Error("unexpected synthetic credential")
			status, body = http.StatusUnauthorized, `{}`
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	adapter := func(token string) *GitHub {
		return &GitHub{token: token, baseURL: githubAPIURL, httpClient: &http.Client{Transport: transport}}
	}
	allowed, refused := adapter("synthetic-allowed"), adapter("synthetic-refused")
	t.Run("success_does_not_leak", func(t *testing.T) {
		if n, err := allowed.ChangedLines(t.Context(), repo, from, first); err != nil || n != 10 {
			t.Fatal("authorized comparison refused", n, err)
		}
		if n, err := refused.ChangedLines(t.Context(), repo, from, first); !hasCode(err, "provider_not_found") || n != 0 {
			t.Fatal("unauthorized adapter did not make its own 404 comparison", n, err)
		}
		if _, err := refused.ChangedLines(t.Context(), repo, from, first); !hasCode(err, "provider_unavailable") {
			t.Fatal("adapter-local failure cooldown not retained", err)
		}
		if n, err := allowed.ChangedLines(t.Context(), repo, from, first); err != nil || n != 10 {
			t.Fatal("unauthorized comparison affected the authorized cache", n, err)
		}
		if allowedCalls.Load() != 1 || refusedCalls.Load() != 1 {
			t.Fatal("wrong comparison request count", allowedCalls.Load(), refusedCalls.Load())
		}
	})
	t.Run("cooldown_does_not_leak", func(t *testing.T) {
		allowedBefore, refusedBefore := allowedCalls.Load(), refusedCalls.Load()
		if n, err := refused.ChangedLines(t.Context(), repo, from, second); !hasCode(err, "provider_not_found") || n != 0 {
			t.Fatal("fixture did not receive a 404", n, err)
		}
		if n, err := allowed.ChangedLines(t.Context(), repo, from, second); err != nil || n != 10 {
			t.Fatal("foreign failure prevented an authorized comparison", n, err)
		}
		if _, err := refused.ChangedLines(t.Context(), repo, from, second); !hasCode(err, "provider_unavailable") {
			t.Fatal("adapter-local failure cooldown not retained", err)
		}
		if n, err := allowed.ChangedLines(t.Context(), repo, from, second); err != nil || n != 10 {
			t.Fatal("authorized cache not retained", n, err)
		}
		if allowedCalls.Load() != allowedBefore+1 || refusedCalls.Load() != refusedBefore+1 {
			t.Fatal("wrong comparison request count", allowedCalls.Load(), refusedCalls.Load())
		}
	})
	// Even a newly built adapter with the same credential cannot inherit an
	// earlier adapter's memo; credential rotation and adapter lifetime stay
	// aligned without retaining any credential-derived cache key.
	fresh := adapter("synthetic-allowed")
	before := allowedCalls.Load()
	if n, err := fresh.ChangedLines(t.Context(), repo, from, first); err != nil || n != 10 || allowedCalls.Load() != before+1 {
		t.Fatal("fresh adapter inherited comparison state", n, err)
	}
}

func TestChangedLinesCanceledBeforeAdmissionAllowsLiveComparison(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"merge_base_commit":{"sha":"` + strings.Repeat("a", 40) + `"},"files":[{"additions":2,"deletions":1}]}`))
	}))
	defer server.Close()
	g := testGitHub(server, "synthetic-secret")
	repo := changedLinesTestRepository("canceled")
	from, to := strings.Repeat("a", 40), strings.Repeat("b", 40)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := g.ChangedLines(ctx, repo, from, to); err != context.Canceled || calls.Load() != 0 {
		t.Errorf("already canceled comparison returned %v after %d calls", err, calls.Load())
	}
	if got, err := g.ChangedLines(t.Context(), repo, from, to); err != nil || got != 3 || calls.Load() != 1 {
		t.Fatalf("live comparison got %d, %v after %d calls", got, err, calls.Load())
	}
}

func TestChangedLinesAmbiguousFileDoesNotCachePartialTotal(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"merge_base_commit":{"sha":"` + strings.Repeat("a", 40) + `"},"files":[{"additions":20,"deletions":1},{"additions":0,"deletions":0}]}`))
	}))
	defer server.Close()
	g := testGitHub(server, "synthetic-secret")
	repo := changedLinesTestRepository("missing-count")
	from, to := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for i := 0; i < 2; i++ {
		if n, err := g.ChangedLines(t.Context(), repo, from, to); n != 0 || err == nil {
			t.Fatal("partial total accepted", n, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("retry marker was lost", calls.Load())
	}
	if n, err := g.ChangedLines(t.Context(), repo, from, from); n != 0 || err != nil {
		t.Fatal("identical commits", n, err)
	}
}

func TestChangedLinesRequiresRequestedMergeBase(t *testing.T) {
	from, to := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, base, files string
		known             bool
	}{
		{"reverse", to, "[]", false},
		{"diverged", strings.Repeat("c", 40), `[{"additions":1,"deletions":2}]`, false},
		{"missing", "", "[]", false},
		{"same-tree", strings.ToUpper(from), "[]", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q},"files":%s}`, tc.base, tc.files)
			}))
			defer server.Close()
			g := testGitHub(server, "synthetic-secret")
			repo := changedLinesTestRepository(tc.name)
			for i := 0; i < 2; i++ {
				n, err := g.ChangedLines(t.Context(), repo, from, to)
				if n != 0 || (err == nil) != tc.known {
					t.Fatalf("attempt %d got %d, %v, want known=%t", i, n, err, tc.known)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("requested comparison %d times", calls.Load())
			}
		})
	}
}
