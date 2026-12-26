package reviewprovider

import (
	"bytes"
	"context"
	"encoding/gob"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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
			// Change only ExpandedSize, preserving the compressed bytes and CRC
			// in the chosen gob format. The exact stream must still validate.
			snapshot, entries, err := readConditionalSnapshot(bytes.NewReader(data))
			if err != nil || len(entries) != 1 {
				t.Fatal("fixture snapshot", len(entries), err)
			}
			entries[0].ExpandedSize = original.expandedSize + tc.delta
			var encoded bytes.Buffer
			encoder := gob.NewEncoder(&encoded)
			if err := encoder.Encode(snapshot); err != nil {
				t.Fatal(err)
			}
			if err := encoder.Encode(&entries[0]); err != nil {
				t.Fatal(err)
			}
			data = encoded.Bytes()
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

func TestConditionalSnapshotExactByteRoundTrip(t *testing.T) {
	entry := conditionalSnapshotEntry{
		Key:     "https://api.github.com/repos/owner/repo/issues/1/comments?",
		ETag:    "\"opaque\xff\"",
		Body:    []byte("[]"),
		Headers: http.Header{"Etag": {"\"opaque\xff\""}, "Link": {"first", "second"}, "X-Raw": {"\xfe"}},
		Used:    51, ExpandedSize: 2, FullTerminalPage: true,
	}
	entry.BodyCRC = crc32.ChecksumIEEE(entry.Body)
	var encoded bytes.Buffer
	encoder := gob.NewEncoder(&encoded)
	snapshot := conditionalSnapshot{Version: conditionalSnapshotVersion, Credential: strings.Repeat("a", 64)}
	if err := encoder.Encode(snapshot); err != nil {
		t.Fatal(err)
	}
	if err := encoder.Encode(entry); err != nil {
		t.Fatal(err)
	}
	decoded, entries, err := readConditionalSnapshot(&encoded)
	if err != nil || decoded != snapshot || len(entries) != 1 || !reflect.DeepEqual(entries[0], entry) {
		t.Fatal("snapshot changed exact HTTP header bytes or entry identity", decoded, entries, err)
	}
}
