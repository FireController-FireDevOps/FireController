//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFirstWakeJournalSyncsDirectoryEntriesBeforeFollower(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(parent, "new", "state")
	leaf := filepath.Join(base, "fc-wake")
	if err := os.MkdirAll(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(leaf, "journal.json")
	var synced []string
	sync := func(path string) error {
		synced = append(synced, path)
		return nil
	}
	if err := ensureWakeJournalParentDurable(journal, sync); err != nil {
		t.Fatal(err)
	}
	want := []string{parent, filepath.Join(parent, "new"), base}
	if len(synced) < len(want) || !slices.Equal(synced[len(synced)-len(want):], want) {
		t.Fatalf("synced %q, want suffix %q", synced, want)
	}
	synced = nil
	if err := ensureWakeJournalParentDurable(journal, sync); err != nil || len(synced) == 0 {
		t.Fatalf("setup retry failed to re-sync an unproven chain: %q, %v", synced, err)
	}
	if err := os.WriteFile(journal, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	synced = nil
	if err := ensureWakeJournalParentDurable(journal, sync); err != nil || len(synced) != 0 {
		t.Fatalf("existing journal unexpectedly synced: %q, %v", synced, err)
	}
}

func TestFirstWakeJournalStopsOnParentSyncFailure(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "journal.json")
	want := errors.New("synthetic parent sync error")
	calls := 0
	err := ensureWakeJournalParentDurable(journal, func(string) error {
		calls++
		return want
	})
	if !errors.Is(err, want) || calls != 1 {
		t.Fatalf("first sync failure should stop setup: calls=%d err=%v", calls, err)
	}
	if _, err := os.Lstat(journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal appeared after directory sync failure: %v", err)
	}
}
