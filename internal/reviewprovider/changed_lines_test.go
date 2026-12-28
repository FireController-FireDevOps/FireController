package reviewprovider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The process-wide comparison cache survives repeated runs with -count.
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
			_, _ = w.Write([]byte(`{"status":"ahead","files":[{"additions":7,"deletions":2},{"additions":1,"deletions":0}]}`))
		case cut:
			_, _ = w.Write([]byte(`{"files":[` + strings.TrimSuffix(strings.Repeat(`{"additions":1,"deletions":0},`, 300), ",") + `]}`))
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
				_, _ = w.Write([]byte(`{"files":` + files + `}`))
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
		_, _ = w.Write([]byte(`{"files":[{"additions":1,"deletions":2}]}`))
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
		_, _ = w.Write([]byte(`{"files":[{"additions":1,"deletions":2}]}`))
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
