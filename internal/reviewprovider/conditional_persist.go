package reviewprovider

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The conditional cache is derived provider data, so a restart must not cost a
// cold refill of every ETag (about 2.1k charged requests on 8 Dec 2026). The
// snapshot only restores what a matching 304 may later confirm; it is never an
// authority on its own and is not part of the backup inventory. Any doubt about
// the file (version, credential, size, checksum) starts the cache empty.
const conditionalSnapshotVersion = 3
const conditionalSnapshotMagic = "FCCACHE\x03"

// Bounded above the in-memory byte cap plus per-entry framing.
const conditionalSnapshotMaxBytes = conditionalMaxBytes + conditionalMaxEntries*4096

// Bound structural allocations separately from retained string bytes. Empty
// header values have zero retained bytes but still require string slots;
// header names also require map buckets. Real HTTP metadata uses much fewer
// fields than these caps, while individual large values remain byte-bounded.
const conditionalSnapshotMaxEntryHeaderSlots = 4096
const conditionalSnapshotMaxHeaderSlots = conditionalMaxEntries * 128

// v3 uses a fixed magic and a credential digest, followed by length-framed
// entries with a checksum covering the entire encoded entry, not just its body.
// Lengths/counts are checked against actual frame bytes before
// decoding: an untrusted gob map count could allocate before validation.
// Old formats are derived cache misses, never passed to a legacy decoder.
type conditionalSnapshot struct {
	Version    int
	Credential string
}

type conditionalSnapshotEntry struct {
	Key              string
	ETag             string
	Body             []byte
	BodyCRC          uint32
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

func readConditionalSnapshot(file io.Reader) (conditionalSnapshot, []conditionalSnapshotEntry, error) {
	bad := errors.New("conditional cache snapshot malformed or unsupported")
	var snapshot conditionalSnapshot
	reader := &io.LimitedReader{R: bufio.NewReader(file), N: conditionalSnapshotMaxBytes + 1}
	var header [len(conditionalSnapshotMagic) + sha256.Size*2]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil || string(header[:len(conditionalSnapshotMagic)]) != conditionalSnapshotMagic {
		return snapshot, nil, bad
	}
	snapshot = conditionalSnapshot{Version: conditionalSnapshotVersion, Credential: string(header[len(conditionalSnapshotMagic):])}
	var entries []conditionalSnapshotEntry
	headerSlots := conditionalSnapshotMaxHeaderSlots
	for {
		var size uint32
		if err := binary.Read(reader, binary.LittleEndian, &size); err == io.EOF {
			if reader.N > 0 {
				return snapshot, entries, nil
			}
			return snapshot, nil, bad
		} else if err != nil || size == 0 || int64(size) >= reader.N || len(entries) >= conditionalMaxEntries {
			return snapshot, nil, bad
		}
		// Grow only as actual bytes arrive; a truncated file claiming a huge
		// frame is not itself enough to allocate that frame.
		frame, err := io.ReadAll(io.LimitReader(reader, int64(size)))
		if err != nil || len(frame) != int(size) {
			return snapshot, nil, bad
		}
		entry, ok := decodeConditionalSnapshotEntry(frame, &headerSlots)
		if !ok {
			return snapshot, nil, bad
		}
		entries = append(entries, entry)
	}
}

func snapshotAppendBytes(dst []byte, data []byte) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(data)))
	return append(dst, data...)
}

func encodeConditionalSnapshotEntry(entry conditionalSnapshotEntry) []byte {
	var flags byte
	if entry.Compressed {
		flags |= 1
	}
	if entry.FullTerminalPage {
		flags |= 2
	}
	frame := []byte{flags}
	frame = binary.LittleEndian.AppendUint64(frame, entry.Used)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(entry.ExpandedSize))
	frame = binary.LittleEndian.AppendUint32(frame, entry.BodyCRC)
	frame = snapshotAppendBytes(frame, []byte(entry.Key))
	frame = snapshotAppendBytes(frame, []byte(entry.ETag))
	frame = snapshotAppendBytes(frame, entry.Body)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(entry.Headers)))
	for key, values := range entry.Headers {
		frame = snapshotAppendBytes(frame, []byte(key))
		frame = binary.LittleEndian.AppendUint32(frame, uint32(len(values)))
		for _, value := range values {
			frame = snapshotAppendBytes(frame, []byte(value))
		}
	}
	return binary.LittleEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
}

func snapshotReadBytes(reader *bytes.Reader, limit int) ([]byte, bool) {
	var size uint32
	if binary.Read(reader, binary.LittleEndian, &size) != nil || uint64(size) > uint64(min(reader.Len(), limit)) {
		return nil, false
	}
	data := make([]byte, int(size))
	_, err := io.ReadFull(reader, data)
	return data, err == nil
}

func decodeConditionalSnapshotEntry(frame []byte, headerSlots *int) (conditionalSnapshotEntry, bool) {
	var entry conditionalSnapshotEntry
	// The checksum detects accidental file corruption, including pagination
	// metadata and validators, before any field can affect cache admission.
	if len(frame) < 4 {
		return entry, false
	}
	payload := frame[:len(frame)-4]
	if crc32.ChecksumIEEE(payload) != binary.LittleEndian.Uint32(frame[len(payload):]) {
		return entry, false
	}
	reader := bytes.NewReader(payload)
	flags, err := reader.ReadByte()
	var expanded uint32
	if err != nil || flags&^3 != 0 || binary.Read(reader, binary.LittleEndian, &entry.Used) != nil ||
		binary.Read(reader, binary.LittleEndian, &expanded) != nil || expanded > githubMaxBody ||
		binary.Read(reader, binary.LittleEndian, &entry.BodyCRC) != nil {
		return entry, false
	}
	entry.ExpandedSize, entry.Compressed, entry.FullTerminalPage = int(expanded), flags&1 != 0, flags&2 != 0
	key, ok := snapshotReadBytes(reader, conditionalMaxBytes)
	if !ok {
		return entry, false
	}
	etag, ok := snapshotReadBytes(reader, 1024)
	if !ok {
		return entry, false
	}
	entry.Key, entry.ETag = string(key), string(etag)
	entry.Body, ok = snapshotReadBytes(reader, githubMaxBody)
	if !ok {
		return entry, false
	}
	var count uint32
	slots := min(*headerSlots, conditionalSnapshotMaxEntryHeaderSlots)
	// Every header needs at least two four-byte lengths (name, value count).
	// Do not preallocate a map or slice using a claimed count.
	if binary.Read(reader, binary.LittleEndian, &count) != nil || uint64(count) > uint64(min(reader.Len()/8, slots)) {
		return entry, false
	}
	slots -= int(count)
	*headerSlots -= int(count)
	entry.Headers = make(http.Header)
	for range count {
		name, ok := snapshotReadBytes(reader, conditionalMaxBytes)
		if !ok || len(name) == 0 {
			return entry, false
		}
		key := string(name)
		if _, exists := entry.Headers[key]; exists {
			return entry, false
		}
		var values uint32
		if binary.Read(reader, binary.LittleEndian, &values) != nil || uint64(values) > uint64(min(reader.Len()/4, slots)) {
			return entry, false
		}
		slots -= int(values)
		*headerSlots -= int(values)
		var items []string
		for range values {
			value, ok := snapshotReadBytes(reader, conditionalMaxBytes)
			if !ok {
				return entry, false
			}
			items = append(items, string(value))
		}
		entry.Headers[key] = items
	}
	return entry, reader.Len() == 0
}

// A checksum of the compressed bytes cannot authenticate ExpandedSize or
// guarantee that the compressed stream is usable. Validate the exact bounded
// expansion before admission, without allocating the expanded body at startup.
func validCompressedSnapshotBody(entry conditionalEntry) bool {
	input := bytes.NewReader(entry.body)
	z, err := zlib.NewReader(input)
	if err != nil {
		return false
	}
	defer z.Close()
	if _, err := io.CopyN(io.Discard, z, int64(entry.expandedSize)); err != nil {
		return false
	}
	var extra [1]byte
	n, err := z.Read(extra[:])
	return n == 0 && err == io.EOF && input.Len() == 0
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
	snapshot, entries, err := readConditionalSnapshot(file)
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
		if len(cache) >= conditionalMaxEntries || !strings.HasPrefix(s.Key, prefix) || s.ETag == "" || len(s.ETag) > 1024 || strings.ContainsAny(s.ETag, "\r\n") || s.Body == nil || crc32.ChecksumIEEE(s.Body) != s.BodyCRC || s.ExpandedSize < 0 || s.ExpandedSize > githubMaxBody || (!s.Compressed && len(s.Body) != s.ExpandedSize) {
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
		if entry.compressed && !validCompressedSnapshotBody(entry) {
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
	for key, entry := range g.cache {
		if entry.body == nil {
			continue
		}
		entries = append(entries, conditionalSnapshotEntry{Key: key, ETag: entry.etag, Body: entry.body, Headers: entry.headers, Used: entry.used, ExpandedSize: entry.expandedSize, Compressed: entry.compressed, FullTerminalPage: entry.fullTerminalPage})
	}
	g.cacheMu.Unlock()
	for i := range entries {
		entries[i].BodyCRC = crc32.ChecksumIEEE(entries[i].Body)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".conditional-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	writer := bufio.NewWriter(temp)
	header := conditionalSnapshotMagic + g.conditionalCredential()
	_, err = writer.WriteString(header)
	written := len(header)
	headerSlots := conditionalSnapshotMaxHeaderSlots
	for i := 0; err == nil && i < len(entries); i++ {
		// Do not replace a valid prior file with a snapshot this reader
		// deliberately cannot admit.
		slots := len(entries[i].Headers)
		limit := min(headerSlots, conditionalSnapshotMaxEntryHeaderSlots)
		for _, values := range entries[i].Headers {
			if slots > limit || len(values) > limit-slots {
				slots = limit + 1
				break
			}
			slots += len(values)
		}
		if slots > limit {
			err = errors.New("conditional cache snapshot exceeds header slot bound")
			break
		}
		headerSlots -= slots
		frame := encodeConditionalSnapshotEntry(entries[i])
		if len(frame) > conditionalSnapshotMaxBytes-written-4 {
			err = errors.New("conditional cache snapshot exceeds size bound")
			break
		}
		err = binary.Write(writer, binary.LittleEndian, uint32(len(frame)))
		if err == nil {
			_, err = writer.Write(frame)
		}
		written += 4 + len(frame)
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
