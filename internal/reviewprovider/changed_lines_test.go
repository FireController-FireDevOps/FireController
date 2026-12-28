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
