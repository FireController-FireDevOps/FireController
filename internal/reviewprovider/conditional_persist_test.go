package reviewprovider

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/gob"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestConditionalSnapshotRestoresOnlyForTheSameCredential(t *testing.T) {
	var conditional, full atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		full.Add(1)
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "cache", "capability.gob")
	first := testGitHub(server, "secret")
	if first.LoadConditional(path) != 0 {
		t.Fatal("missing snapshot must start empty")
	}
	if _, err := first.IssueComments(context.Background(), "owner/repo", 1); err != nil {
		t.Fatal(err)
	}
	if err := first.SaveConditional(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("snapshot must be owner-only", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		token    string
		file     []byte
		restored bool
	}{
		{"same credential", "secret", data, true},
		{"other credential", "other", data, false},
		{"truncated", "secret", data[:len(data)/2], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, tc.file, 0o600); err != nil {
				t.Fatal(err)
			}
			conditional.Store(0)
			full.Store(0)
			g := testGitHub(server, tc.token)
			if got := g.LoadConditional(path) > 0; got != tc.restored {
				t.Fatal("restored", got)
			}
			if _, err := g.IssueComments(context.Background(), "owner/repo", 1); err != nil {
				t.Fatal(err)
			}
			if tc.restored != (conditional.Load() == 1 && full.Load() == 0) {
				t.Fatal("conditional", conditional.Load(), "full", full.Load())
			}
		})
	}
}

func TestConditionalSnapshotV3ExactByteRoundTrip(t *testing.T) {
	entry := conditionalSnapshotEntry{
		Key:     "https://api.github.com/repos/owner/repo/issues/1/comments?",
		ETag:    "\"opaque\xff\"",
		Body:    []byte("[]"),
		Headers: http.Header{"Etag": {"\"opaque\xff\""}, "Link": {"first", "second"}, "X-Raw": {"\xfe"}},
		Used:    51, ExpandedSize: 2, FullTerminalPage: true,
	}
	entry.BodyCRC = crc32.ChecksumIEEE(entry.Body)
	frame := encodeConditionalSnapshotEntry(entry)
	headerSlots := conditionalSnapshotMaxHeaderSlots
	decoded, ok := decodeConditionalSnapshotEntry(frame, &headerSlots)
	if !ok || !reflect.DeepEqual(decoded, entry) {
		t.Fatal("snapshot changed exact HTTP header bytes or entry identity", decoded)
	}
}

func TestConditionalSnapshotRejectsForgedCountsAndLegacy(t *testing.T) {
	header := []byte(conditionalSnapshotMagic + strings.Repeat("a", 64))
	entry := conditionalSnapshotEntry{Key: "https://api.github.com/user?", ETag: "etag", Body: []byte("{}"), ExpandedSize: 2}
	entry.BodyCRC = crc32.ChecksumIEEE(entry.Body)
	frame := encodeConditionalSnapshotEntry(entry)
	record := func(frame []byte) []byte {
		out := append([]byte(nil), header...)
		out = binary.LittleEndian.AppendUint32(out, uint32(len(frame)))
		return append(out, frame...)
	}
	payload := frame[:len(frame)-4]
	checksum := func(data []byte) []byte {
		return binary.LittleEndian.AppendUint32(data, crc32.ChecksumIEEE(data))
	}
	hugeCount := append([]byte(nil), payload...)
	binary.LittleEndian.PutUint32(hugeCount[len(hugeCount)-4:], ^uint32(0))
	// A single actual header name followed by a forged huge value count.
	hugeValues := append([]byte(nil), payload...)
	binary.LittleEndian.PutUint32(hugeValues[len(hugeValues)-4:], 1)
	hugeValues = snapshotAppendBytes(hugeValues, []byte("X-Name"))
	hugeValues = binary.LittleEndian.AppendUint32(hugeValues, ^uint32(0))
	// A huge key length at the first variable-length field.
	hugeField := append([]byte(nil), payload...)
	binary.LittleEndian.PutUint32(hugeField[17:], ^uint32(0))
	legacy := new(bytes.Buffer)
	if err := gob.NewEncoder(legacy).Encode(conditionalSnapshot{Version: 1, Credential: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	old := []byte("FCCACHE\x02" + strings.Repeat("a", 64))
	old = binary.LittleEndian.AppendUint32(old, uint32(len(payload)))
	old = append(old, payload...)
	tooMany := append([]byte(nil), header...)
	for range conditionalMaxEntries + 1 {
		tooMany = binary.LittleEndian.AppendUint32(tooMany, uint32(len(frame)))
		tooMany = append(tooMany, frame...)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"header_count", record(checksum(hugeCount))},
		{"header_value_count", record(checksum(hugeValues))},
		{"field_length", record(checksum(hugeField))},
		{"frame_size", binary.LittleEndian.AppendUint32(append([]byte(nil), header...), ^uint32(0))},
		{"truncated_frame", binary.LittleEndian.AppendUint32(append([]byte(nil), header...), conditionalSnapshotMaxBytes/2)},
		{"trailing_byte", append(record(frame), 1)},
		{"trailing_inside_frame", record(checksum(append(append([]byte(nil), payload...), 1)))},
		{"too_many_entries", tooMany},
		{"legacy_gob", legacy.Bytes()},
		{"legacy_v2_body_checksum", old},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, entries, err := readConditionalSnapshot(bytes.NewReader(tc.data))
			if err == nil || entries != nil {
				t.Fatal("damaged snapshot accepted", err, len(entries))
			}
		})
	}
}

func TestConditionalSnapshotHeaderSlotBudget(t *testing.T) {
	header := []byte(conditionalSnapshotMagic + strings.Repeat("a", 64))
	entry := conditionalSnapshotEntry{Key: "https://api.github.com/user?", ETag: "etag", Body: []byte("{}"), ExpandedSize: 2}
	entry.BodyCRC = crc32.ChecksumIEEE(entry.Body)
	record := func(dst, frame []byte) []byte {
		dst = binary.LittleEndian.AppendUint32(dst, uint32(len(frame)))
		return append(dst, frame...)
	}
	// A complete frame with actual empty values would pass byte/count
	// consistency, but must fail the independent structural allocation cap.
	entry.Headers = http.Header{"X-Many": make([]string, conditionalSnapshotMaxEntryHeaderSlots)}
	tooManyValues := encodeConditionalSnapshotEntry(entry)
	// Names alone also consume slots; don't allocate thousands of map entries
	// from a structurally oversized frame.
	entry.Headers = make(http.Header)
	for i := range conditionalSnapshotMaxEntryHeaderSlots + 1 {
		entry.Headers[strconv.Itoa(i)] = nil
	}
	tooManyNames := encodeConditionalSnapshotEntry(entry)
	entry.Headers = http.Header{"X-Many": make([]string, conditionalSnapshotMaxEntryHeaderSlots-1)}
	atLimit := encodeConditionalSnapshotEntry(entry)
	tooManyAcrossSnapshot := append([]byte(nil), header...)
	for range conditionalSnapshotMaxHeaderSlots/conditionalSnapshotMaxEntryHeaderSlots + 1 {
		tooManyAcrossSnapshot = record(tooManyAcrossSnapshot, atLimit)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"names", record(append([]byte(nil), header...), tooManyNames)},
		{"values", record(append([]byte(nil), header...), tooManyValues)},
		{"aggregate", tooManyAcrossSnapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, entries, err := readConditionalSnapshot(bytes.NewReader(tc.data)); err == nil || entries != nil {
				t.Fatal("structurally oversized snapshot accepted", len(entries), err)
			}
		})
	}
	// A large value is charged by bytes, not mistaken for many slots.
	entry.Headers = http.Header{"X-Large": {strings.Repeat("x", 2<<20)}}
	_, entries, err := readConditionalSnapshot(bytes.NewReader(record(append([]byte(nil), header...), encodeConditionalSnapshotEntry(entry))))
	if err != nil || len(entries) != 1 || !reflect.DeepEqual(entries[0], entry) {
		t.Fatal("valid large header refused", err)
	}
}

func TestConditionalSnapshotCorruptedExpandedSizeForcesFreshRead(t *testing.T) {
	var conditional, full atomic.Int32
	body := []byte(`["` + strings.Repeat("x", 2*conditionalCompressionThreshold) + `"]`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == "\"v1\"" {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		full.Add(1)
		w.Header().Set("ETag", "\"v1\"")
		_, _ = w.Write(body)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "cache")
	first := testGitHub(server, "secret")
	first.LoadConditional(path)
	read := func(g *GitHub) {
		t.Helper()
		data, _, status, err := g.requestBytes(t.Context(), http.MethodGet, "/user", nil, nil)
		if err != nil || status != http.StatusOK || !bytes.Equal(data, body) {
			t.Fatal("provider read failed", status, err)
		}
	}
	read(first)
	original, ok := first.cache[server.URL+"/user?"]
	if !ok || !original.compressed {
		t.Fatal("fixture must use real compression")
	}
	if err := first.SaveConditional(); err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		delta      int
		wantLoaded int
	}{
		{"healthy", 0, 1}, {"size_too_small", -1, 0}, {"size_too_large", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := append([]byte(nil), valid...)
			// Change only ExpandedSize (after frame length, flags and Used);
			// the serialized compressed body and its CRC stay untouched.
			offset := len(conditionalSnapshotMagic) + 64 + 4 + 1 + 8
			binary.LittleEndian.PutUint32(data[offset:], uint32(original.expandedSize+tc.delta))
			// Independently exercise bounded expansion validation: the frame
			// checksum is valid but ExpandedSize disagrees with the stream.
			frameStart := len(conditionalSnapshotMagic) + 64 + 4
			binary.LittleEndian.PutUint32(data[len(data)-4:], crc32.ChecksumIEEE(data[frameStart:len(data)-4]))
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			conditional.Store(0)
			full.Store(0)
			g := testGitHub(server, "secret")
			if got := g.LoadConditional(path); got != tc.wantLoaded {
				t.Fatal("restored damaged representation", got)
			}
			read(g)
			if got := full.Load(); got != int32(1-tc.wantLoaded) {
				t.Fatal("wrong initial provider path", got, conditional.Load())
			}
			read(g)
			if full.Load() != int32(1-tc.wantLoaded) || conditional.Load() != int32(1+tc.wantLoaded) {
				t.Fatal("healthy revalidation was not restored", full.Load(), conditional.Load())
			}
		})
	}
}

func TestConditionalSnapshotCorruptMetadataForcesFreshRead(t *testing.T) {
	var conditional, full atomic.Int32
	body := []byte("[]")
	link := "<https://api.github.com/user?page=2>; rel=\"next\""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == "\"v1\"" {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		full.Add(1)
		w.Header().Set("ETag", "\"v1\"")
		w.Header().Set("Link", link)
		_, _ = w.Write(body)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "cache")
	first := testGitHub(server, "secret")
	first.LoadConditional(path)
	read := func(g *GitHub) {
		t.Helper()
		data, headers, status, err := g.requestBytes(t.Context(), http.MethodGet, "/user", nil, nil)
		if err != nil || status != http.StatusOK || !bytes.Equal(data, body) || headers.Get("Link") != link {
			t.Fatal("provider read changed retained response", status, err, headers)
		}
	}
	read(first)
	if err := first.SaveConditional(); err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	frameStart := len(conditionalSnapshotMagic) + 64 + 4
	replace := func(data []byte, from, to string) {
		t.Helper()
		i := bytes.Index(data[frameStart:], []byte(from))
		if i < 0 || len(from) != len(to) {
			t.Fatal("fixture metadata not present", from)
		}
		copy(data[frameStart+i:], to)
	}
	for _, tc := range []struct {
		name       string
		change     func([]byte)
		wantLoaded int
	}{
		{"healthy", func([]byte) {}, 1},
		{"terminal flag", func(data []byte) { data[frameStart] ^= 2 }, 0},
		{"link", func(data []byte) { replace(data, "rel=\"next\"", "rel=\"last\"") }, 0},
		{"etag", func(data []byte) { replace(data, "\"v1\"", "\"v2\"") }, 0},
		{"key", func(data []byte) { replace(data, server.URL+"/user?", server.URL+"/vser?") }, 0},
		{"used", func(data []byte) { data[frameStart+1] ^= 1 }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := append([]byte(nil), valid...)
			tc.change(data)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			full.Store(0)
			conditional.Store(0)
			g := testGitHub(server, "secret")
			if got := g.LoadConditional(path); got != tc.wantLoaded {
				t.Fatal("restored damaged metadata", got)
			}
			read(g)
			read(g)
			if full.Load() != int32(1-tc.wantLoaded) || conditional.Load() != int32(1+tc.wantLoaded) {
				t.Fatal("wrong provider path", full.Load(), conditional.Load())
			}
		})
	}
}
