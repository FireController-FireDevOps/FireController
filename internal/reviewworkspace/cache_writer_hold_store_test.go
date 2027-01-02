package reviewworkspace

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func cacheWriterMetadataFixture(t *testing.T) (*Manager, string) {
	t.Helper()
	// TempDir may create its returned child with default directory bits.
	// Match the production manager's explicitly private owned root instead.
	root := filepath.Join(t.TempDir(), "owned")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"repositories", "workspaces", "repositories/41.git"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manager := &Manager{root: root}
	if err := manager.layout(); err != nil {
		t.Fatal("fixture does not match private manager layout", err)
	}
	return manager, filepath.Join(root, "repositories", cacheWriterHoldMark+"41.git.json")
}

func TestCacheWriterHoldMetadataRetainsExactAttemptAcrossRestart(t *testing.T) {
	m, marker := cacheWriterMetadataFixture(t)
	if hold, err := m.readCacheWriterHold(41); err != nil || hold != nil {
		t.Fatal("expected initial absence", err)
	}
	if err := m.persistCacheWriterHold(41, "attempt-1"); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	restarted := &Manager{root: m.root}
	if hold, err := restarted.readCacheWriterHold(41); err != nil || hold == nil || hold.AttemptID != "attempt-1" {
		t.Fatal("retained attempt unavailable", err)
	}
	if err := restarted.persistCacheWriterHold(41, "attempt-2"); err == nil {
		t.Fatal("retained hold overwritten")
	}
	if err := restarted.settleCacheWriterHold(41, "attempt-1", cacheWriterUnknown); err == nil {
		t.Fatal("unknown completion settled hold")
	}
	if err := restarted.settleCacheWriterHold(41, "attempt-2", cacheWriterConfirmedAbsent); err == nil {
		t.Fatal("other attempt settled hold")
	}
	if retained, err := os.ReadFile(marker); err != nil || !bytes.Equal(retained, original) {
		t.Fatal("retained marker changed", err)
	}
	if err := restarted.settleCacheWriterHold(41, "attempt-1", cacheWriterConfirmedAbsent); err != nil {
		t.Fatal(err)
	}
	if hold, err := restarted.readCacheWriterHold(41); err != nil || hold != nil {
		t.Fatal("confirmed absence did not settle marker", err)
	}
	if err := restarted.persistCacheWriterHold(41, "attempt-2"); err != nil {
		t.Fatal(err)
	}
	if err := restarted.settleCacheWriterHold(41, "attempt-2", cacheWriterConfirmedNotStarted); err != nil {
		t.Fatal(err)
	}
}

func TestCacheWriterHoldMetadataRefusesUnreadableMarker(t *testing.T) {
	m, marker := cacheWriterMetadataFixture(t)
	partial := []byte("{")
	if err := os.WriteFile(marker, partial, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.readCacheWriterHold(41); err == nil {
		t.Fatal("incomplete marker treated as absent")
	}
	if err := m.persistCacheWriterHold(41, "attempt-1"); err == nil {
		t.Fatal("incomplete marker overwritten")
	}
	if err := m.settleCacheWriterHold(41, "attempt-1", cacheWriterConfirmedNotStarted); err == nil {
		t.Fatal("incomplete marker settled")
	}
	if retained, err := os.ReadFile(marker); err != nil || !bytes.Equal(retained, partial) {
		t.Fatal("incomplete marker changed", err)
	}
}

func TestCacheWriterHoldMetadataSurvivesCacheInitialization(t *testing.T) {
	m, _ := cacheWriterMetadataFixture(t)
	if hold, err := m.readCacheWriterHold(42); err != nil || hold != nil {
		t.Fatal("expected absent marker before initialization", err)
	}
	if err := m.persistCacheWriterHold(42, "attempt-1"); err != nil {
		t.Fatal(err)
	}
	cache, err := m.CachePath(42)
	if err != nil || os.Mkdir(cache, 0o700) != nil {
		t.Fatal("fixture initialization failed", err)
	}
	if hold, err := m.readCacheWriterHold(42); err != nil || hold == nil || hold.AttemptID != "attempt-1" {
		t.Fatal("initialization obscured the retained marker", err)
	}
	if err := m.settleCacheWriterHold(42, "attempt-1", cacheWriterConfirmedAbsent); err != nil {
		t.Fatal(err)
	}
}
