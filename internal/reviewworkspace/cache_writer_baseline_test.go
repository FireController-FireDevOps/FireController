package reviewworkspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCacheWriterBaselineRequiresFreshInitialization(t *testing.T) {
	m, _ := cacheWriterMetadataFixture(t)
	known, err := m.readCacheWriterBaseline(41)
	if err != nil || known {
		t.Fatal("absent baseline became qualified", err)
	}
	cache, err := m.CachePath(41)
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(cache); err != nil || len(entries) != 0 {
		t.Fatal("read inflated the empty placeholder", err)
	}
	if err := m.persistCacheWriterHold(41, "init-1"); err != nil {
		t.Fatal(err)
	}
	witness, err := m.prepareCacheWriterBaseline(41, "init-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.establishCacheWriterBaseline(41, "init-1", cacheWriterConfirmedAbsent, nil); err == nil {
		t.Fatal("missing pre-initialization witness qualified cache")
	}
	if err := m.establishCacheWriterBaseline(41, "init-1", cacheWriterUnknown, witness); err == nil {
		t.Fatal("unknown disposition qualified cache")
	}
	// Replace only an empty synthetic fixture with a new synthetic directory.
	// No actual Git initialization or process execution is involved.
	if err := os.Rename(cache, filepath.Join(m.root, "empty-fixture")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "fixture"), []byte("ordinary metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.establishCacheWriterBaseline(41, "init-1", cacheWriterConfirmedAbsent, witness); err != nil {
		t.Fatal(err)
	}
	if known, err := m.readCacheWriterBaseline(41); err != nil || !known {
		t.Fatal("qualified baseline unavailable", err)
	}
	if hold, err := m.readCacheWriterHold(41); err != nil || hold == nil {
		t.Fatal("baseline establishment settled the writer hold", err)
	}
	if err := m.settleCacheWriterHold(41, "init-1", cacheWriterConfirmedAbsent); err != nil {
		t.Fatal(err)
	}
	restarted := &Manager{root: m.root}
	if known, err := restarted.readCacheWriterBaseline(41); err != nil || !known {
		t.Fatal("qualified baseline not retained across restart", err)
	}
	if err := os.Rename(cache, filepath.Join(m.root, "qualified-fixture")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if known, err := restarted.readCacheWriterBaseline(41); err == nil || known {
		t.Fatal("parent baseline qualified a different generation")
	}
}

func TestCacheWriterBaselineDoesNotQualifyLegacyCache(t *testing.T) {
	m, _ := cacheWriterMetadataFixture(t)
	cache, err := m.CachePath(41)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "fixture"), []byte("legacy metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	if known, err := m.readCacheWriterBaseline(41); err != nil || known {
		t.Fatal("legacy cache qualified without baseline", err)
	}
	if err := m.persistCacheWriterHold(41, "init-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.prepareCacheWriterBaseline(41, "init-1"); err == nil {
		t.Fatal("legacy nonempty cache obtained a fresh initialization witness")
	}
	if known, err := m.readCacheWriterBaseline(41); err != nil || known {
		t.Fatal("legacy cache acquired baseline", err)
	}
	if hold, err := m.readCacheWriterHold(41); err != nil || hold == nil {
		t.Fatal("refused qualification cleared hold", err)
	}
}
