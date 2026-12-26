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
	"strings"
	"sync/atomic"
	"testing"
)

func TestConditionalSnapshotRestoresOnlyForTheSameCredential(t *testing.T) {
	var conditional, full atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		full.Add(1)
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("X-Example", "header-data")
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
		{"missing checksum", "secret", data[:len(data)-1], false},
		{"trailing junk", "secret", append(bytes.Clone(data), 0), false},
		{"changed validator", "secret", bytes.Replace(data, []byte(`"v1"`), []byte(`"v2"`), 1), false},
		{"changed key", "secret", bytes.Replace(data, []byte("/owner/"), []byte("/other/"), 1), false},
		{"changed header", "secret", bytes.Replace(data, []byte("header-data"), []byte("header-datb"), 1), false},
		{"changed body", "secret", bytes.Replace(data, []byte{2, '[', ']'}, []byte{2, '{', '}'}, 1), false},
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

// Version one checked the body alone. Keep its exact gob header here so
// adding fields to the current writer does not change the upgrade fixture.
type legacySnapshot struct {
	Version    int
	Credential string
}

func legacyReplies(t *testing.T, credential string, entries ...conditionalSnapshotEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := gob.NewEncoder(&b)
	if err := enc.Encode(legacySnapshot{Version: 1, Credential: credential}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		entry.BodyCRC = crc32.ChecksumIEEE(entry.Body)
		if err := enc.Encode(entry); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

func TestConditionalSnapshotUpgradeAndRollback(t *testing.T) {
	g, err := NewGitHub("synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cache.gob")
	target := "/repos/owner/repo/commits/" + strings.Repeat("a", 40) + "/check-runs?filter=all&page=1&per_page=100"
	body := []byte(`{"total_count":0,"check_runs":[]}`)
	entry := conditionalSnapshotEntry{Key: githubAPIURL + target, ETag: `"v1"`, Body: body, ExpandedSize: len(body)}
	old := legacyReplies(t, g.conditionalCredential(), entry)
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	if got := g.LoadConditional(path); got != 0 {
		t.Fatal("trusted a legacy validator", got)
	}
	if replies, err := ReadSavedReplies(t.Context(), path); err != nil || len(replies) != 1 || replies[0].Read != 1 {
		t.Fatal("lost deploy replay", replies, err)
	}
	g.RememberReply(target, string(body))
	if err := g.SaveConditional(); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	// The old release decodes this header and returns a cache miss on
	// any version other than one, before attempting to read entries.
	var header legacySnapshot
	if err := gob.NewDecoder(file).Decode(&header); err != nil || header.Version == 1 {
		t.Fatal("unsafe rollback", err, header.Version)
	}
	if replies, err := ReadSavedReplies(t.Context(), path); err != nil || len(replies) != 1 || replies[0].Read != 1 {
		t.Fatal(replies, err)
	}
}

func TestConditionalSnapshotBoundsCollections(t *testing.T) {
	entry := conditionalSnapshotEntry{Key: "example", ETag: "example", Body: []byte("[]"), ExpandedSize: 2}
	for _, n := range []int{snapshotEntrySlots - 1, snapshotEntrySlots, snapshotMetadataBytes + 1} {
		entry.Headers = http.Header{"X-Empty": make([]string, n)}
		_, entries, err := readConditionalSnapshot(bytes.NewReader(legacyReplies(t, "", entry)), true)
		if n < snapshotEntrySlots {
			if err != nil || len(entries) != 1 {
				t.Fatal(n, err)
			}
		} else if err == nil || entries != nil {
			t.Fatal("accepted excessive header slots", n)
		}
	}
	entry.Headers = http.Header{"X-Empty": make([]string, snapshotEntrySlots-1)}
	many := make([]conditionalSnapshotEntry, snapshotHeaderSlots/snapshotEntrySlots+1)
	for i := range many {
		many[i] = entry
	}
	if _, got, err := readConditionalSnapshot(bytes.NewReader(legacyReplies(t, "", many...)), true); err == nil || got != nil {
		t.Fatal("accepted too many aggregate slots")
	}
	// A single oversized value cannot consume the whole file budget.
	large := legacyReplies(t, "", conditionalSnapshotEntry{Body: make([]byte, githubMaxBody+snapshotMetadataBytes+1)})
	in := bytes.NewReader(large)
	if _, got, err := readConditionalSnapshot(in, true); err == nil || got != nil || in.Len() == 0 {
		t.Fatal("read beyond one entry", err, in.Len())
	}
}
