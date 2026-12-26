package reviewprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConditionalGETRevalidatesAuthenticatedBodiesAndPageLinks(t *testing.T) {
	var calls atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("credential missing")
		}
		calls.Add(1)
		etag := `"first"`
		if r.URL.Query().Get("page") == "2" {
			etag = `"second"`
		}
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", etag)
		if r.URL.Query().Get("page") != "2" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/owner/repo/issues/1/comments?page=2&per_page=100>; rel="next"`, server.URL))
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	g := testGitHub(server, "secret")
	for range 2 {
		if _, err := g.IssueComments(context.Background(), "owner/repo", 1); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 4 {
		t.Fatal("every page must revalidate, including links retained through 304", calls.Load())
	}
	if len(g.cache) != 2 {
		t.Fatal("page cache", len(g.cache))
	}
}

// The 304 is an observation of this retained representation, not merely an
// update to a future cache lookup. Its Date belongs to the returned headers.
func TestConditionalGETReturnsRevalidationDateWithoutMutatingEarlierResponse(t *testing.T) {
	var calls atomic.Int32
	firstDate := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Format(http.TimeFormat)
	laterDate := time.Date(2026, 12, 26, 12, 5, 0, 0, time.UTC).Format(http.TimeFormat)
	const path = "/repos/owner/repo/issues/1/comments"
	const body = "[{}]"
	etag := `"stable"`
	link := `<https://example.invalid/page2>; rel="next"`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			if r.Header.Get("If-None-Match") != "" {
				t.Error("first read was conditional")
			}
			w.Header().Set("Date", firstDate)
			w.Header().Set("ETag", etag)
			w.Header().Set("Link", link)
			_, _ = w.Write([]byte(body))
		case 2:
			if r.Header.Get("If-None-Match") != etag {
				t.Error("cached response was not revalidated")
			}
			w.Header().Set("Date", laterDate)
			// A 304 is not allowed to substitute a different page Link.
			w.Header().Set("Link", "untrusted replacement")
			w.WriteHeader(http.StatusNotModified)
		case 3:
			if r.Header.Get("If-None-Match") != etag {
				t.Error("cache was mutated by returned headers")
			}
			w.Header().Set("Date", "invalid date")
			w.WriteHeader(http.StatusNotModified)
		default:
			t.Error("unexpected provider call")
		}
	}))
	defer server.Close()
	g := testGitHub(server, "secret")
	quota := NewGitHubQuota()
	g.SetQuotaTelemetry(quota)
	read := func() http.Header {
		t.Helper()
		data, headers, status, err := g.requestBytes(t.Context(), http.MethodGet, path, nil, nil)
		if err != nil || status != http.StatusOK || string(data) != body || headers.Get("Link") != link || headers.Get("ETag") != etag {
			t.Fatalf("unexpected revalidation response %q %+v %d %v", data, headers, status, err)
		}
		return headers
	}
	first := read()
	later := read()
	if first.Get("Date") != firstDate || later.Get("Date") != laterDate {
		t.Fatalf("Date first=%q later=%q, want %q / %q", first.Get("Date"), later.Get("Date"), firstDate, laterDate)
	}
	later.Set("Date", "caller mutation")
	later.Set("Link", "caller mutation")
	fallback := read()
	if fallback.Get("Date") != laterDate || first.Get("Date") != firstDate || first.Get("Link") != link {
		t.Fatal("invalid date or caller mutation changed retained or earlier header")
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected provider calls", calls.Load())
	}
	actualSize := 0
	for key, entry := range g.cache {
		actualSize += len(key) + conditionalSize(entry)
		if entry.headers.Get("Date") != laterDate {
			t.Fatal("stored Date is stale")
		}
	}
	if len(g.cache) != 1 || g.cacheBytes != actualSize || g.cacheBytes > conditionalMaxBytes {
		t.Fatal("cache accounting changed", len(g.cache), g.cacheBytes, actualSize)
	}
	row := g.conditionalCounts["issue_comments"]
	if row.Hits != 2 || row.Misses != 1 || row.Stored != 1 || row.Responses200 != 1 {
		t.Fatalf("unexpected conditional counts %+v", row)
	}
	var requests, conditional, notModified int
	for _, row := range quota.rows {
		requests += row.requests
		conditional += row.conditional
		notModified += row.notModified
	}
	if requests != 3 || conditional != 2 || notModified != 2 {
		t.Fatal("quota observation mismatch", requests, conditional, notModified)
	}
}

func TestHostedObservationFindsAllowanceAfterFullCachedTerminalPage(t *testing.T) {
	allowance, intent, posting, provider, earliest := allowanceFixture(t)
	query, reply := allowance.IssueComments[0], allowance.IssueComments[1]
	reply.Body = hostedAllowanceGeneratedEnvelope + hostedAllowanceAvailableBasePlan
	var appended atomic.Bool
	var oldPageValidated, newPageRead atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := "/repos/owner/repo/issues/1/comments"
		if r.URL.Path != path {
			_, _ = w.Write([]byte("[]"))
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		etag := fmt.Sprintf("\"page-%d\"", page)
		if r.Header.Get("If-None-Match") == etag {
			if page == 1 && appended.Load() {
				oldPageValidated.Store(true)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		link := func(n int, rel string) string {
			return fmt.Sprintf("<%s%s?page=%d&per_page=100>; rel=%s", serverURL(r), path, n, rel)
		}
		var rows []githubIssueComment
		switch page {
		case 1, 2:
			if page == 1 || appended.Load() {
				w.Header().Add("Link", link(page+1, "next"))
			}
			if page == 2 {
				w.Header().Add("Link", link(1, "prev"))
			}
			for i := 0; i < 100; i++ {
				rows = append(rows, githubIssueComment{ID: int64(1000 + (page-1)*100 + i), Body: "Earlier discussion", User: githubActor{ID: posting.ID, Login: posting.Login, Type: posting.Kind}, CreatedAt: earliest.Add(-time.Minute).Format(time.RFC3339), UpdatedAt: earliest.Add(-time.Minute).Format(time.RFC3339)})
			}
		case 3:
			newPageRead.Store(true)
			for _, comment := range []IssueComment{query, reply} {
				rows = append(rows, githubIssueComment{ID: comment.ID, Body: comment.Body, User: githubActor{ID: comment.Author.ID, Login: comment.Author.Login, Type: comment.Author.Kind}, CreatedAt: comment.CreatedAt.Format(time.RFC3339), UpdatedAt: comment.UpdatedAt.Format(time.RFC3339)})
			}
		default:
			t.Errorf("unexpected page %d", page)
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	defer server.Close()
	g := testGitHub(server, "secret")
	g.SetQuotaTelemetry(NewGitHubQuota())
	warm, err := g.ObserveHosted(t.Context(), "owner/repo", 1)
	if err != nil || !warm.Complete || len(warm.IssueComments) != 200 {
		t.Fatalf("warm history has %d comments: %v", len(warm.IssueComments), err)
	}
	appended.Store(true)
	next, err := g.ObserveHosted(t.Context(), "owner/repo", 1)
	if err != nil || !next.Complete || len(next.IssueComments) != 202 || !oldPageValidated.Load() || !newPageRead.Load() {
		t.Fatalf("grown history has %d comments, preceding page revalidated=%t, new page read=%t: %v", len(next.IssueComments), oldPageValidated.Load(), newPageRead.Load(), err)
	}
	if g.conditionalCounts["issue_comments"].TerminalPageBypass == 0 {
		t.Fatal("intentional terminal-page bypass not diagnosed")
	}
	got, err := ResolveHostedAllowance(HostedAllowanceSnapshot{IssueComments: next.IssueComments, Complete: next.Complete, ObservedAt: next.ObservedAt}, intent, posting, provider, earliest)
	if err != nil || got.State != "available_observed" || got.QueryCommentID != query.ID || got.ResponseCommentID != reply.ID {
		t.Fatalf("could not attribute original allowance reply: %+v %v", got, err)
	}
}

func TestConditionalGETNeverUsesCacheOnErrorOrAcrossCredentials(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer other" || r.Header.Get("Authorization") == "" {
			if r.Header.Get("If-None-Match") != "" {
				t.Error("foreign credential cache used")
			}
		}
		if n == 2 {
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(429)
			return
		}
		if n == 3 {
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", `"repo"`)
		_, _ = w.Write([]byte(`{"id":1,"full_name":"owner/repo","default_branch":"main"}`))
	}))
	defer server.Close()
	g := testGitHub(server, "secret")
	if _, err := g.Repository(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Repository(context.Background(), 1); !hasCode(err, "provider_rate_limited") {
		t.Fatal("cached body concealed provider error", err)
	}
	if _, err := g.Repository(context.Background(), 1); err != nil {
		t.Fatal("safe retry must revalidate original cached response", err)
	}
	for _, token := range []string{"other", ""} {
		if _, err := testGitHub(server, token).Repository(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 5 {
		t.Fatal(calls.Load())
	}
}

func TestConditionalGETBoundsConcurrentReadsAndInvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"valid"`)
		if r.URL.Path == "/invalid" {
			_, _ = w.Write([]byte(`{"duplicate":1,"duplicate":2}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	g := testGitHub(server, "secret")
	var wg sync.WaitGroup
	for n := range 300 {
		wg.Go(func() {
			var out map[string]any
			if err := g.getJSON(context.Background(), fmt.Sprintf("/entry/%d", n), nil, &out); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var out map[string]any
	if err := g.getJSON(context.Background(), "/invalid", nil, &out); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	if len(g.cache) > conditionalMaxEntries || g.cacheBytes > conditionalMaxBytes {
		t.Fatal("unbounded cache", len(g.cache), g.cacheBytes)
	}
	for key := range g.cache {
		if strings.Contains(key, "invalid") {
			t.Fatal("invalid JSON retained")
		}
	}
}

func TestPullNullableMergeabilityRemainsExplicit(t *testing.T) {
	for _, v := range []struct{ wire, want string }{{"null", "unknown"}, {"true", "mergeable"}, {"false", "conflicting"}} {
		t.Run(v.wire, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"title":"Selected","number":1,"state":"open","merged":false,"mergeable":%s,"head":{"sha":"%s","repo":null},"base":{"sha":"%s","ref":"main","repo":{"id":1,"full_name":"owner/repo","default_branch":"main"}},"changed_files":0}`, v.wire, strings.Repeat("a", 40), strings.Repeat("b", 40))
			}))
			defer server.Close()
			p, err := testGitHub(server, "secret").Pull(context.Background(), "owner/repo", 1)
			if err != nil || p.Mergeability != v.want {
				t.Fatal(p, err)
			}
		})
	}
}

func TestPullRetainsDetailedMergeStateFromExistingRequest(t *testing.T) {
	for _, state := range []string{"clean", "blocked", "behind", "dirty", "draft", "has_hooks", "unstable", "unknown", "future-provider-state"} {
		t.Run(state, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = fmt.Fprintf(w, `{"title":"Selected","number":1,"state":"open","merged":false,"mergeable":true,"mergeable_state":%q,"head":{"sha":"%s","repo":null},"base":{"sha":"%s","ref":"main","repo":{"id":1,"full_name":"owner/repo","default_branch":"main"}},"changed_files":0}`, state, strings.Repeat("a", 40), strings.Repeat("b", 40))
			}))
			defer server.Close()
			p, err := testGitHub(server, "secret").Pull(t.Context(), "owner/repo", 1)
			want := strings.ToUpper(state)
			if state == "future-provider-state" {
				want = "UNKNOWN"
			}
			if err != nil || p.MergeStateStatus != want || calls.Load() != 1 {
				t.Fatal(p, err, calls.Load())
			}
		})
	}
}

func TestConditionalGETByteBudgetAndMutationsAreNotCached(t *testing.T) {
	g := &GitHub{token: "secret"}
	body := []byte(`"` + strings.Repeat("x", 5<<20) + `"`)
	for n := range 4 {
		request, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("https://api.github.com/entry/%d", n), nil)
		response := &http.Response{StatusCode: 200, Header: http.Header{"Etag": []string{`"large"`}}}
		g.rememberConditional(request, response, body)
	}
	if len(g.cache) != 4 || g.cacheBytes > conditionalMaxBytes {
		t.Fatal("compressed bodies exceeded retained budget", len(g.cache), g.cacheBytes)
	}
	before := len(g.cache)
	request, _ := http.NewRequest(http.MethodPost, "https://api.github.com/mutation", nil)
	g.rememberConditional(request, &http.Response{StatusCode: 200, Header: http.Header{"Etag": []string{`"mutation"`}}}, []byte(`{}`))
	if len(g.cache) != before {
		t.Fatal("mutation cached")
	}
}

// Uncached history and branch reads must neither use an older cached response
// nor replace the cache with the uncached observation.
func TestConditionalGETExplicitBypassSkipsLookupAndRetention(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		wantHeader := ""
		if n == 4 {
			wantHeader = `"cached"`
		}
		if got := r.Header.Get("If-None-Match"); got != wantHeader {
			t.Errorf("read %d ETag = %q, want %q", n, got, wantHeader)
		}
		switch n {
		case 1:
			w.Header().Set("ETag", `"first-uncached"`)
			_, _ = w.Write([]byte(`{"value":1}`))
		case 2:
			w.Header().Set("ETag", `"cached"`)
			_, _ = w.Write([]byte(`{"value":2}`))
		case 3:
			w.Header().Set("ETag", `"second-uncached"`)
			_, _ = w.Write([]byte(`{"value":3}`))
		case 4:
			w.WriteHeader(http.StatusNotModified)
		default:
			t.Error("unexpected request", n)
		}
	}))
	defer server.Close()
	g := testGitHub(server, "secret")
	for _, tc := range []struct {
		cache bool
		want  string
	}{
		{false, `{"value":1}`}, {true, `{"value":2}`}, {false, `{"value":3}`}, {true, `{"value":2}`},
	} {
		data, _, status, err := g.requestBytesWithConditional(t.Context(), http.MethodGet, "/fixture", nil, nil, tc.cache)
		if err != nil || status != http.StatusOK || string(data) != tc.want {
			t.Fatalf("cache=%t: response=%s status=%d err=%v", tc.cache, data, status, err)
		}
	}
	if calls.Load() != 4 {
		t.Fatal("unexpected request count", calls.Load())
	}
}

// A 304 may add Date or replace a multi-valued Date header, changing the
// actual retained size even when the body and ETag are unchanged.
func TestConditionalRevalidationTracksDateByteDelta(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://example.invalid/facts", nil)
	req.Header.Set("If-None-Match", `"stable"`)
	key := req.URL.String()
	entry := conditionalEntry{etag: `"stable"`, body: []byte(`{}`), headers: http.Header{}}
	g := &GitHub{cache: map[string]conditionalEntry{key: entry}, cacheBytes: conditionalSize(entry) + len(key)}
	assertSize := func() {
		t.Helper()
		want := 0
		for k, e := range g.cache {
			want += len(k) + conditionalSize(e)
		}
		if g.cacheBytes != want || g.cacheBytes < 0 || g.cacheBytes > conditionalMaxBytes {
			t.Fatalf("cache byte accounting = %d, want %d", g.cacheBytes, want)
		}
	}
	date := "Sun, 06 Nov 1994 08:49:37 GMT"
	g.revalidatedConditional(req, g.cache[key], http.Header{"Date": {date}})
	assertSize()
	if got := g.cache[key].headers.Get("Date"); got != date {
		t.Fatal("304 did not update Date", got)
	}
	if entry.headers.Get("Date") != "" {
		t.Fatal("304 mutated the in-flight entry's headers")
	}
	old := g.cache[key]
	old.headers.Add("Date", "Sunday, 06-Nov-94 08:49:37 GMT")
	g.cache[key] = old
	g.cacheBytes = conditionalSize(old) + len(key)
	g.revalidatedConditional(req, g.cache[key], http.Header{"Date": {date}})
	assertSize()
	if len(g.cache[key].headers.Values("Date")) != 1 {
		t.Fatal("304 retained obsolete duplicate Date values")
	}
}

func TestConditionalRevalidationDoesNotExceedRetainedByteCap(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://example.invalid/facts", nil)
	req.Header.Set("If-None-Match", `"stable"`)
	key := req.URL.String()
	otherKey := "https://example.invalid/other"
	other := conditionalEntry{etag: `"other"`, body: []byte(`[]`), headers: http.Header{}}
	otherSize := conditionalSize(other) + len(otherKey)
	entry := conditionalEntry{etag: `"stable"`, headers: http.Header{}}
	entry.body = make([]byte, conditionalMaxBytes-otherSize-conditionalSize(entry)-len(key))
	g := &GitHub{cache: map[string]conditionalEntry{key: entry, otherKey: other}, cacheBytes: conditionalMaxBytes}
	g.revalidatedConditional(req, g.cache[key], http.Header{"Date": {"Sun, 06 Nov 1994 08:49:37 GMT"}})
	if _, ok := g.cache[key]; ok || g.cacheBytes != otherSize || len(g.cache) != 1 {
		t.Fatalf("304 growth exceeded cap or corrupted remaining cache accounting: entries=%d bytes=%d", len(g.cache), g.cacheBytes)
	}
	if got := g.cache[otherKey]; got.etag != other.etag {
		t.Fatal("unrelated cache entry was lost", got.etag)
	}
}

func TestConditionalImplicitFirstTerminalPageRefreshesLinks(t *testing.T) {
	for _, envelope := range []bool{false, true} {
		for _, legacy := range []bool{false, true} {
			t.Run(fmt.Sprintf("envelope=%t/legacy=%t", envelope, legacy), func(t *testing.T) {
				rows := make([]int, githubPageSize)
				body, _ := json.Marshal(rows)
				if envelope {
					body, _ = json.Marshal(map[string]any{"total_count": githubPageSize, "workflow_runs": rows})
				}
				var calls, conditional atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("per_page") != "100" || r.URL.Query().Has("page") {
						t.Error("expected implicit first page")
					}
					n := calls.Add(1)
					if r.Header.Get("If-None-Match") != "" {
						conditional.Add(1)
						w.WriteHeader(http.StatusNotModified)
						return
					}
					w.Header().Set("ETag", `"stable"`)
					if n > 1 {
						w.Header().Set("Link", "<"+serverURL(r)+r.URL.Path+"?page=2&per_page=100>; rel=next")
					}
					_, _ = w.Write(body)
				}))
				defer server.Close()
				g := testGitHub(server, "synthetic")
				query := url.Values{"per_page": {"100"}}
				read := func() http.Header {
					t.Helper()
					_, h, status, err := g.requestBytes(t.Context(), http.MethodGet, "/inventory", query, nil)
					if err != nil || status != http.StatusOK {
						t.Fatalf("status=%d err=%v", status, err)
					}
					return h
				}
				if h := read(); h.Get("Link") != "" {
					t.Fatal("fixture was not terminal")
				}
				for key, entry := range g.cache {
					if !entry.fullTerminalPage || !entry.terminalChecked {
						t.Fatal("implicit full page not classified")
					}
					if legacy {
						entry.fullTerminalPage, entry.terminalChecked = false, false
						g.cache[key] = entry
					}
				}
				if h := read(); h.Get("Link") == "" || calls.Load() != 2 || conditional.Load() != 0 {
					t.Fatal("full terminal page exposed stale continuation", h, calls.Load(), conditional.Load())
				}
			})
		}
	}
}

func TestSettledConditionalRequiresLiveDateBeyondProviderSecond(t *testing.T) {
	const path = "/repos/owner/repo/actions/runs/1/attempts/1/jobs"
	// HTTP Date has whole-second precision even though the provider identity
	// may have stopped changing later in that same second.
	notBefore := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	var served atomic.Int64
	served.Store(notBefore.Unix())
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Date", time.Unix(served.Load(), 0).UTC().Format(http.TimeFormat))
		w.Header().Set("ETag", `"stable"`)
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	query := url.Values{"per_page": {"100"}, "page": {"1"}}
	g := testGitHub(server, "synthetic")
	snapshot := filepath.Join(t.TempDir(), "cache")
	g.LoadConditional(snapshot)
	read := func(g *GitHub) {
		t.Helper()
		if _, _, code, err := g.requestBytes(t.Context(), http.MethodGet, path, query, nil); err != nil || code != http.StatusOK {
			t.Fatalf("status=%d err=%v", code, err)
		}
	}
	settled := func(g *GitHub, after time.Time) bool {
		t.Helper()
		_, _, ok := g.settledConditional(path, query, after)
		return ok
	}
	read(g)
	if settled(g, notBefore) {
		t.Fatal("same provider second was accepted as settled")
	}
	served.Store(notBefore.Add(time.Second).Unix())
	read(g)
	if !settled(g, notBefore) || settled(g, notBefore.Add(500*time.Millisecond)) {
		t.Fatal("later 304 did not establish the exact whole-second margin")
	}
	if err := g.SaveConditional(); err != nil {
		t.Fatal(err)
	}
	reopened := testGitHub(server, "synthetic")
	if reopened.LoadConditional(snapshot) != 1 || settled(reopened, notBefore) {
		t.Fatal("disk header alone proved live settled authority")
	}
	read(reopened)
	if !settled(reopened, notBefore) || calls.Load() != 3 {
		t.Fatal("live 304 did not restore settled authority", calls.Load())
	}
}

func TestSettledConditionalRejectsAmbiguousDateAndReplacedGeneration(t *testing.T) {
	const path = "/jobs"
	query := url.Values{}
	g := &GitHub{token: "synthetic", baseURL: "https://example.invalid"}
	req := httptest.NewRequest(http.MethodGet, g.baseURL+path+"?", nil)
	cutoff := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	date := cutoff.Add(time.Minute).Format(http.TimeFormat)
	response := func(dates ...string) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Etag": {"\"stable\""}, "Date": dates}}
	}
	settled := func() bool {
		_, _, ok := g.settledConditional(path, query, cutoff)
		return ok
	}
	for _, dates := range [][]string{{date, date}, {time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)}} {
		g.rememberConditional(req, response(dates...), []byte("{}"))
		if settled() {
			t.Fatal("ambiguous or future provider Date proved settlement", dates)
		}
	}
	g.rememberConditional(req, response(cutoff.Format(http.TimeFormat)), []byte("{}"))
	inFlight, ok := g.conditionalRequest(req)
	if !ok {
		t.Fatal("missing in-flight conditional request")
	}
	// Even a matching opaque ETag does not identify the exact in-flight cache
	// generation; a newer 200 may retain different pagination metadata.
	g.rememberConditional(req, response(cutoff.Format(http.TimeFormat)), []byte("{}"))
	g.revalidatedConditional(req, inFlight, http.Header{"Date": {date}})
	if settled() {
		t.Fatal("in-flight 304 promoted a replacement cache entry")
	}
	current, ok := g.conditionalRequest(req)
	if !ok {
		t.Fatal("missing current conditional request")
	}
	g.revalidatedConditional(req, current, http.Header{"Date": {date}})
	if !settled() {
		t.Fatal("exact live matching 304 did not establish settlement")
	}
}

func TestSettledConditionalFullTerminalPageRequiresLiveInventory(t *testing.T) {
	const path = "/repos/owner/repo/actions/runs/1/attempts/1/jobs"
	cutoff := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                        string
		count                       int
		continues, legacy, reusable bool
	}{
		{name: "full-terminal", count: 100},
		{name: "legacy-full-terminal", count: 100, legacy: true},
		{name: "short-terminal", count: 99, reusable: true},
		{name: "full-nonterminal", count: 100, continues: true, reusable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, conditional atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if r.Header.Get("If-None-Match") != "" {
					conditional.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("Date", cutoff.Add(time.Minute).Format(http.TimeFormat))
				w.Header().Set("ETag", `"stable"`)
				total := tc.count
				if tc.continues || n > 1 {
					total++
					w.Header().Set("Link", "<"+serverURL(r)+r.URL.Path+"?page=2&per_page=100>; rel=next")
				}
				body, _ := json.Marshal(map[string]any{"total_count": total, "jobs": make([]int, tc.count)})
				_, _ = w.Write(body)
			}))
			defer server.Close()
			g := testGitHub(server, "synthetic")
			query := url.Values{"per_page": {"100"}, "page": {"1"}}
			read := func() http.Header {
				t.Helper()
				_, headers, status, err := g.requestBytes(t.Context(), http.MethodGet, path, query, nil)
				if err != nil || status != http.StatusOK {
					t.Fatalf("status=%d err=%v", status, err)
				}
				return headers
			}
			read()
			if tc.legacy {
				for key, entry := range g.cache {
					entry.fullTerminalPage, entry.terminalChecked = false, false
					g.cache[key] = entry
				}
			}
			_, _, ok := g.settledConditional(path, query, cutoff)
			if ok != tc.reusable {
				t.Fatalf("retained settlement=%t, want %t", ok, tc.reusable)
			}
			if !ok {
				if h := read(); h.Get("Link") == "" || calls.Load() != 2 || conditional.Load() != 0 {
					t.Fatal("full terminal page did not force a fresh successor witness", h, calls.Load(), conditional.Load())
				}
			} else if calls.Load() != 1 {
				t.Fatal("settled short or nonterminal page performed an extra read")
			}
		})
	}
}
