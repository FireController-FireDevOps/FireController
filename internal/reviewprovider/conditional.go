package reviewprovider

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// Metadata, publication pages and CI inventories share this adapter's cache.
// Keep a larger small-response working set without increasing retained bytes.
const conditionalMaxEntries = 2048

// 11 Dec 2026: at 16 MiB the cache evicted under byte pressure every minute
// and a restart still cost ~1.3k charged reads re-reading every PR.
const conditionalMaxBytes = 48 << 20

type conditionalEntry struct {
	etag             string
	body             []byte
	headers          http.Header
	used             uint64
	expandedSize     int
	compressed       bool
	fullTerminalPage bool
	// The persisted flag predates implicit first pages and envelope detection.
	// These witnesses deliberately do not survive loading a disk snapshot.
	terminalChecked bool
	generation      uint64
	liveDate        time.Time
}

// A cached Link without rel=next describes an apparent end. On a full
// page that conclusion can become stale while the ETag remains unchanged.
func paginationContinues(headers []string) bool {
	for _, value := range headers {
		links, err := parseLinkHeader(value)
		if err != nil {
			return false
		}
		for _, link := range links {
			if link.next {
				return true
			}
		}
	}
	return false
}

// A full terminal page can gain a successor without its representation changing.
// GitHub also defaults an omitted page to page one, and uses several bounded
// JSON envelopes for inventory endpoints.
func fullConditionalPage(query url.Values, data []byte, headers http.Header) bool {
	if query.Get("per_page") != strconv.Itoa(githubPageSize) || paginationContinues(headers.Values("Link")) {
		return false
	}
	var rows []json.RawMessage
	if json.Unmarshal(data, &rows) == nil {
		return len(rows) == githubPageSize
	}
	var envelope struct {
		Runs   []json.RawMessage `json:"workflow_runs"`
		Jobs   []json.RawMessage `json:"jobs"`
		Checks []json.RawMessage `json:"check_runs"`
	}
	return json.Unmarshal(data, &envelope) == nil &&
		(len(envelope.Runs) == githubPageSize || len(envelope.Jobs) == githubPageSize || len(envelope.Checks) == githubPageSize)
}

func (entry *conditionalEntry) terminalPageRequiresFresh(query url.Values) bool {
	if query.Get("per_page") != strconv.Itoa(githubPageSize) {
		return false
	}
	if !entry.terminalChecked {
		entry.terminalChecked = true
		// Old snapshots may have a false flag even for a full terminal page.
		// Recompute against the exact retained representation before using it.
		if !entry.fullTerminalPage && !paginationContinues(entry.headers.Values("Link")) {
			data, err := entry.decodedBody()
			entry.fullTerminalPage = err != nil || fullConditionalPage(query, data, entry.headers)
		}
	}
	return entry.fullTerminalPage
}

// Only an unambiguous Date from a live provider response may witness settled
// data. An implausibly future Date is not evidence of elapsed provider time.
func liveConditionalDate(headers http.Header) time.Time {
	dates := headers.Values("Date")
	if len(dates) != 1 {
		return time.Time{}
	}
	date, err := http.ParseTime(dates[0])
	if err != nil || date.After(time.Now()) {
		return time.Time{}
	}
	return date
}

// Cache scope is one authenticated adapter. It never substitutes for a server
// read: only a matching 304 permits reuse, including the original page links.
func (g *GitHub) conditionalRequest(request *http.Request) (conditionalEntry, bool) {
	if request.Method != http.MethodGet || g.token == "" {
		return conditionalEntry{}, false
	}
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	entry, ok := g.cache[request.URL.String()]
	if ok {
		g.recordConditionalLocked(request.URL.Path, "hit")
	} else {
		g.recordConditionalLocked(request.URL.Path, "miss")
	}
	if ok {
		g.cacheClock++
		entry.used = g.cacheClock
		if entry.generation == 0 {
			entry.generation = g.cacheClock
		}
		g.cache[request.URL.String()] = entry
		request.Header.Set("If-None-Match", entry.etag)
	}
	return entry, ok
}

// settledConditional returns a retained 200 body without revalidation. Only a
// caller holding an immutable identity may use it, and only for a response
// with a live provider Date at least a whole second after notBefore (HTTP Date
// has only second precision). A restored header alone is not live evidence.
// Any doubt returns false so the caller reads normally.
func (g *GitHub) settledConditional(path string, query url.Values, notBefore time.Time) ([]byte, http.Header, bool) {
	if g.token == "" {
		return nil, nil, false
	}
	key := strings.TrimRight(g.baseURL, "/") + path + "?" + query.Encode()
	g.cacheMu.Lock()
	entry, ok := g.cache[key]
	if ok {
		g.cacheClock++
		entry.used = g.cacheClock
		g.cache[key] = entry
	}
	g.cacheMu.Unlock()
	if !ok || entry.body == nil {
		return nil, nil, false
	}
	if entry.liveDate.IsZero() || notBefore.IsZero() || entry.liveDate.Before(notBefore.Add(time.Second)) {
		return nil, nil, false
	}
	// A settled body and its old total are not independent evidence that a
	// full terminal inventory has no successor. Apply the same freshness
	// requirement as conditional network revalidation before retaining it.
	if entry.terminalPageRequiresFresh(query) {
		return nil, nil, false
	}
	data, err := entry.decodedBody()
	if err != nil {
		return nil, nil, false
	}
	return data, entry.headers.Clone(), true
}

// A matching 304 proves the retained body is current as of its Date, as HTTP
// caches update stored headers on revalidation. Only Date is refreshed.
func (g *GitHub) revalidatedConditional(request *http.Request, validated conditionalEntry, headers http.Header) {
	date := headers.Get("Date")
	if _, err := http.ParseTime(date); err != nil {
		return
	}
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	key := request.URL.String()
	if entry, ok := g.cache[key]; ok && entry.etag == request.Header.Get("If-None-Match") && entry.generation == validated.generation {
		oldSize := conditionalSize(entry) + len(key)
		entry.headers = entry.headers.Clone()
		entry.headers.Set("Date", date)
		entry.liveDate = liveConditionalDate(headers)
		entry.terminalChecked, entry.fullTerminalPage = validated.terminalChecked, validated.fullTerminalPage
		newSize := conditionalSize(entry) + len(key)
		if g.cacheBytes-oldSize+newSize > conditionalMaxBytes {
			// The in-flight 304 still owns its retained entry, but keeping
			// this updated cache entry would exceed the retained byte cap.
			delete(g.cache, key)
			g.cacheBytes -= oldSize
			g.recordConditionalLocked(request.URL.Path, "eviction")
			g.recordConditionalLocked(request.URL.Path, "byte_pressure")
			return
		}
		g.cacheBytes += newSize - oldSize
		g.cache[key] = entry
	}
}

func conditionalSize(entry conditionalEntry) int {
	n := len(entry.etag) + len(entry.body)
	for k, values := range entry.headers {
		n += len(k)
		for _, v := range values {
			n += len(v)
		}
	}
	return n
}

func (g *GitHub) rememberConditional(request *http.Request, response *http.Response, data []byte) {
	if request.Method != http.MethodGet || g.token == "" || response.StatusCode != http.StatusOK {
		return
	}
	etag := response.Header.Get("ETag")
	// A syntactically invalid JSON response is never retained. Typed shape and
	// pagination validation still run for every fresh or revalidated response.
	cacheable := etag != "" && len(etag) <= 1024 && !strings.ContainsAny(etag, "\r\n") && !strings.Contains(strings.ToLower(response.Header.Get("Cache-Control")), "no-store") && strictjson.Validate(data) == nil
	entry := conditionalEntry{etag: etag, headers: response.Header.Clone(), terminalChecked: true, liveDate: liveConditionalDate(response.Header)}
	bodyAllowed := len(data) <= githubMaxBody
	if cacheable && bodyAllowed {
		entry.body, entry.compressed = encodeConditionalBody(data)
		entry.expandedSize = len(data)
		entry.fullTerminalPage = fullConditionalPage(request.URL.Query(), data, entry.headers)
	}
	size := conditionalSize(entry) + len(request.URL.String())
	if !cacheable || !bodyAllowed {
		size += len(data)
	}
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	key := request.URL.String()
	g.recordConditionalLocked(request.URL.Path, "response_200")
	if etag != "" {
		g.recordConditionalLocked(request.URL.Path, "etag_present")
	}
	if etag == "" {
		g.recordConditionalLocked(request.URL.Path, "no_etag")
	}
	if etag != "" && (len(etag) > 1024 || strings.ContainsAny(etag, "\r\n")) {
		g.recordConditionalLocked(request.URL.Path, "invalid_etag")
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Cache-Control")), "no-store") {
		g.recordConditionalLocked(request.URL.Path, "no_store")
	}
	if !cacheable && etag != "" && len(etag) <= 1024 && !strings.ContainsAny(etag, "\r\n") && !strings.Contains(strings.ToLower(response.Header.Get("Cache-Control")), "no-store") {
		g.recordConditionalLocked(request.URL.Path, "invalid_json")
	}
	if size > conditionalMaxBytes {
		g.recordConditionalLocked(request.URL.Path, "oversize")
	}
	if old, ok := g.cache[key]; ok {
		g.cacheBytes -= conditionalSize(old) + len(key)
		delete(g.cache, key)
	}
	if !cacheable || !bodyAllowed || size > conditionalMaxBytes {
		return
	}
	for len(g.cache) >= conditionalMaxEntries || g.cacheBytes+size > conditionalMaxBytes {
		g.recordConditionalLocked(request.URL.Path, "eviction")
		if len(g.cache) >= conditionalMaxEntries {
			g.recordConditionalLocked(request.URL.Path, "entry_pressure")
		}
		if g.cacheBytes+size > conditionalMaxBytes {
			g.recordConditionalLocked(request.URL.Path, "byte_pressure")
		}
		var oldest string
		var clock uint64
		for k, candidate := range g.cache {
			if oldest == "" || candidate.used < clock {
				oldest, clock = k, candidate.used
			}
		}
		old := g.cache[oldest]
		g.cacheBytes -= conditionalSize(old) + len(oldest)
		delete(g.cache, oldest)
	}
	if g.cache == nil {
		g.cache = make(map[string]conditionalEntry)
	}
	g.cacheClock++
	entry.used = g.cacheClock
	entry.generation = g.cacheClock
	g.cache[key] = entry
	g.cacheBytes += size
	g.recordConditionalLocked(request.URL.Path, "stored")
}
