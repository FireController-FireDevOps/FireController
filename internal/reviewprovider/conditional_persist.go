package reviewprovider

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// The conditional cache is derived provider data, so a restart must not cost a
// cold refill of every ETag (about 2.1k charged requests on 8 Dec 2026). The
// snapshot only restores what a matching 304 may later confirm; it is never an
// authority on its own and is not part of the backup inventory. Any doubt about
// the file (version, credential, size, checksum) starts the cache empty.
const conditionalSnapshotVersion = 2

// A file size alone cannot bound the cost of a gob map of string slices.
// Empty values take one wire byte, but each needs a string slot in memory.
const (
	snapshotMetadataBytes = 64 << 10
	snapshotEntrySlots    = 4096
	snapshotHeaderSlots   = conditionalMaxEntries * 128
)

// Bounded above the in-memory byte cap plus per-entry framing.
const conditionalSnapshotMaxBytes = conditionalMaxBytes + conditionalMaxEntries*4096

// The header and each entry are separate gob values, so neither side buffers
// the whole snapshot: transient memory is one entry, not the whole cache.
type conditionalSnapshot struct {
	Version    int
	Credential string
	Count      int
}

type conditionalSnapshotEntry struct {
	Key              string
	ETag             string
	Body             []byte
	BodyCRC          uint32 // Only legacy replies used by deploy replay.
	Headers          http.Header
	Used             uint64
	ExpandedSize     int
	Compressed       bool
	FullTerminalPage bool
}

// The cache is scoped to one authenticated adapter, so the file is bound to a
// digest of the base URL and credential. Another token never reuses it.
func (g *GitHub) conditionalCredential() string {
	digest := sha256.Sum256([]byte("github-conditional-cache:v1\x00" + g.baseURL + "\x00" + g.token))
	return hex.EncodeToString(digest[:])
}

// Scan each gob value once without materializing its header collections.
// Only a bounded record with little metadata may reach the map decoder.
// Both decoders see exactly the same bytes, including gob type definitions.
func readConditionalSnapshot(file io.Reader, replay bool) (conditionalSnapshot, []conditionalSnapshotEntry, error) {
	var snapshot conditionalSnapshot
	bad := errors.New("conditional cache snapshot malformed or unsupported")
	var wire bytes.Buffer
	limited := &io.LimitedReader{R: io.TeeReader(file, &wire)}
	input := bufio.NewReader(limited)
	scan, decode := gob.NewDecoder(input), gob.NewDecoder(&wire)
	checksum := crc32.NewIEEE()
	remaining := conditionalSnapshotMaxBytes
	read := func(value any, limit int) (int, error) {
		limited.N = int64(min(remaining+1, limit) - input.Buffered())
		err := scan.Decode(value)
		// The scanner may read ahead. The second decoder reads a bytes.Buffer
		// directly, so it consumes only the current value.
		size := wire.Len() - input.Buffered()
		if size < 0 || size > remaining || size > limit || err == io.EOF && size != 0 {
			return 0, bad
		}
		if err == nil {
			remaining -= size
			checksum.Write(wire.Bytes()[:size])
		}
		return size, err
	}
	if _, err := read(&snapshot, snapshotMetadataBytes); err != nil {
		return snapshot, nil, err
	}
	// Replay can still check old bodies offline. Loading a cache for
	// live requests would also have to trust the unverified ETag and URL.
	legacy := replay && snapshot.Version == 1 && snapshot.Count == 0
	if (!legacy && snapshot.Version != conditionalSnapshotVersion) || snapshot.Count < 0 || snapshot.Count > conditionalMaxEntries {
		return snapshot, nil, bad
	}
	// Discard the value the scanner already read, without building it.
	if err := decode.DecodeValue(reflect.Value{}); err != nil {
		return snapshot, nil, err
	}
	slots := snapshotHeaderSlots
	entries := make([]conditionalSnapshotEntry, 0, snapshot.Count)
	for legacy || len(entries) < snapshot.Count {
		var probe struct{ Body []byte }
		n, err := read(&probe, githubMaxBody+snapshotMetadataBytes)
		if legacy && err == io.EOF {
			return snapshot, entries, nil
		}
		if err != nil || len(entries) >= conditionalMaxEntries || len(probe.Body) > githubMaxBody || n-len(probe.Body) > snapshotMetadataBytes {
			return snapshot, nil, bad
		}
		entry := conditionalSnapshotEntry{Body: probe.Body}
		if err := decode.Decode(&entry); err != nil {
			return snapshot, nil, err
		}
		if !admitSnapshotHeaders(entry.Headers, &slots) {
			return snapshot, nil, bad
		}
		entries = append(entries, entry)
	}
	// The final gob value checks the exact encoding of every preceding byte,
	// including credential, keys, validators, headers and pagination flags.
	want := checksum.Sum32()
	var got uint32
	if _, err := read(&got, 64); err != nil || got != want {
		return snapshot, nil, bad
	}
	limited.N = 1 // Probe the file beyond the checksum, even at a record boundary.
	if _, err := input.ReadByte(); err != io.EOF {
		return snapshot, nil, bad
	}
	return snapshot, entries, nil
}

func admitSnapshotHeaders(headers http.Header, remaining *int) bool {
	n := len(headers)
	for _, values := range headers {
		n += len(values)
	}
	if n > snapshotEntrySlots || n > *remaining {
		return false
	}
	*remaining -= n
	return true
}

// LoadConditional restores a snapshot written by SaveConditional and remembers
// path for later saves. A missing or unusable file is not an error.
func (g *GitHub) LoadConditional(path string) int {
	g.cacheMu.Lock()
	g.cachePath = path
	g.cacheMu.Unlock()
	if g.token == "" {
		return 0
	}
	file, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer file.Close()
	snapshot, entries, err := readConditionalSnapshot(file, false)
	if err != nil || snapshot.Credential != g.conditionalCredential() {
		return 0
	}
	// Most recently used entries are admitted first so the same caps evict
	// the oldest, exactly as live insertion would.
	sort.Slice(entries, func(i, j int) bool { return entries[i].Used > entries[j].Used })
	prefix := strings.TrimRight(g.baseURL, "/") + "/"
	cache := make(map[string]conditionalEntry, len(entries))
	bytes := 0
	for _, s := range entries {
		if len(cache) >= conditionalMaxEntries || !strings.HasPrefix(s.Key, prefix) || s.ETag == "" || len(s.ETag) > 1024 || strings.ContainsAny(s.ETag, "\r\n") || s.Body == nil || s.ExpandedSize < 0 || s.ExpandedSize > githubMaxBody || (!s.Compressed && len(s.Body) != s.ExpandedSize) {
			continue
		}
		if _, dup := cache[s.Key]; dup {
			continue
		}
		entry := conditionalEntry{etag: s.ETag, body: s.Body, headers: s.Headers, used: s.Used, expandedSize: s.ExpandedSize, compressed: s.Compressed, fullTerminalPage: s.FullTerminalPage}
		if entry.headers == nil {
			entry.headers = http.Header{}
		}
		size := conditionalSize(entry) + len(s.Key)
		if bytes+size > conditionalMaxBytes {
			continue
		}
		cache[s.Key] = entry
		bytes += size
	}
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	// Loading happens before any provider read; a live cache is never replaced.
	if len(g.cache) > 0 {
		return 0
	}
	for _, entry := range cache {
		g.cacheClock = max(g.cacheClock, entry.used)
	}
	g.cache, g.cacheBytes = cache, bytes
	return len(g.cache)
}

// SaveConditional atomically replaces the snapshot at the loaded path. Entries
// are copied under the lock without copying bodies (stored bodies and header
// maps are never mutated in place), then streamed to disk outside it.
func (g *GitHub) SaveConditional() error {
	g.cacheMu.Lock()
	path := g.cachePath
	if path == "" || g.token == "" {
		g.cacheMu.Unlock()
		return nil
	}
	entries := make([]conditionalSnapshotEntry, 0, len(g.cache))
	slots := snapshotHeaderSlots
	for key, entry := range g.cache {
		// Leave room for gob field lengths and the first entry's type definitions.
		if entry.body == nil || len(key)+conditionalSize(entry)-len(entry.body) > snapshotMetadataBytes/2 || !admitSnapshotHeaders(entry.headers, &slots) {
			continue
		}
		entries = append(entries, conditionalSnapshotEntry{Key: key, ETag: entry.etag, Body: entry.body, Headers: entry.headers, Used: entry.used, ExpandedSize: entry.expandedSize, Compressed: entry.compressed, FullTerminalPage: entry.fullTerminalPage})
	}
	g.cacheMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".conditional-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	writer := bufio.NewWriter(temp)
	checksum := crc32.NewIEEE()
	encoder := gob.NewEncoder(io.MultiWriter(writer, checksum))
	err = encoder.Encode(conditionalSnapshot{Version: conditionalSnapshotVersion, Credential: g.conditionalCredential(), Count: len(entries)})
	for i := 0; err == nil && i < len(entries); i++ {
		err = encoder.Encode(&entries[i])
	}
	if err == nil {
		err = encoder.Encode(checksum.Sum32())
	}
	if err == nil {
		err = writer.Flush()
	}
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Join(errors.New("conditional cache snapshot write failed"), err)
	}
	return os.Rename(temp.Name(), path)
}
