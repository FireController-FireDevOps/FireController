package search

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestSearchReportsReadGenerationReadiness(t *testing.T) {
	f := newFixture(t)
	f.note("one", "oldgeneration")
	f.must(f.index.follow(t.Context()))
	if got := f.search("one", "oldgeneration", ""); got.Indexing || got.Counts.Note != 1 {
		t.Fatalf("old generation: %+v", got)
	}

	replacement := New(f.store, filepath.Join(t.TempDir(), "private"))
	f.must(replacement.open(t.Context()))
	t.Cleanup(replacement.close)

	request := httptest.NewRequest("GET", "/api/v1/projects/project_one/search", nil)
	request.SetPathValue("project_id", "project_one")
	request.Header.Set("Authorization", "Bearer "+readerToken("one"))
	scope, err := f.store.Scope(request, "read")
	f.must(err)

	type answer struct {
		results Results
		err     error
	}
	done := make(chan answer, 1)
	f.index.mu.Lock()
	locked := true
	defer func() {
		if locked {
			f.index.mu.Unlock()
		}
	}()
	go func() {
		results, err := f.index.Search(t.Context(), scope, "oldgeneration", "", 0, "")
		done <- answer{results, err}
	}()

	// The search has acquired its query slot, but cannot select the reader
	// generation until this lock is released. Replace it at that boundary.
	deadline := time.After(2 * time.Second)
	for len(f.index.slots) == 0 {
		select {
		case <-deadline:
			t.Fatal("search did not acquire its query slot")
		case <-time.After(time.Millisecond):
		}
	}
	f.index.reader, replacement.reader = replacement.reader, f.index.reader
	f.index.writer, replacement.writer = replacement.writer, f.index.writer
	f.index.built.Store(false)
	f.index.mu.Unlock()
	locked = false

	select {
	case got := <-done:
		f.must(got.err)
		if !got.results.Indexing || got.results.Counts != (Counts{}) || len(got.results.Items) != 0 {
			t.Fatalf("replacement generation readiness did not match its hits: %+v", got.results)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("search did not finish")
	}
}

func TestReopenedIndexReportsStartupComparisonUntilComplete(t *testing.T) {
	f := newFixture(t)
	f.note("one", "beforestartup")
	f.must(f.index.follow(t.Context()))
	f.index.close()
	f.note("one", "whileoffline")
	f.must(f.index.open(t.Context()))
	if !f.index.built.Load() {
		t.Fatal("fixture must reopen a previously built index")
	}
	if got := f.search("one", "beforestartup", ""); !got.Indexing || got.Counts.Note != 1 {
		t.Fatalf("reopened old matches: %+v", got)
	}
	if got := f.search("one", "whileoffline", ""); !got.Indexing || len(got.Items) != 0 {
		t.Fatalf("reopened incomplete matches: %+v", got)
	}
	f.must(f.index.compare(t.Context()))
	if got := f.search("one", "whileoffline", ""); got.Indexing || got.Counts.Note != 1 || len(got.Items) != 1 {
		t.Fatalf("completed startup comparison: %+v", got)
	}
	f.note("one", "ordinarylag")
	if got := f.search("one", "ordinarylag", ""); got.Indexing || len(got.Items) != 0 {
		t.Fatalf("ordinary freshness lag must not report startup: %+v", got)
	}
}
