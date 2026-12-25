package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type wakeTestDirectory struct {
	sync func() error
}

func (d wakeTestDirectory) Sync() error { return d.sync() }
func (wakeTestDirectory) Close() error  { return nil }

func TestWakeJournalDirectoryFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.json")
	old := wakeState{Cursor: "old", Pending: map[string]client.HostWakeAttentionItem{}}
	next := wakeState{Cursor: "new", Pending: map[string]client.HostWakeAttentionItem{}}
	if err := writeState(path, old); err != nil {
		t.Fatal(err)
	}
	checkCursor := func(want string) {
		t.Helper()
		state, err := readState(path)
		if err != nil || state.Cursor != want {
			t.Fatalf("cursor=%q err=%v; want %q", state.Cursor, err, want)
		}
	}

	err := writeStateWithDirectory(path, next, func(dir string) (wakeJournalDirectory, error) {
		if dir != filepath.Dir(path) {
			t.Fatalf("unexpected journal directory %q", dir)
		}
		checkCursor(old.Cursor)
		return nil, os.ErrPermission
	})
	if !errors.Is(err, os.ErrPermission) || errors.Is(err, errWakeJournalCommitUncertain) {
		t.Fatalf("pre-rename failure: %v", err)
	}
	checkCursor(old.Cursor)

	syncErr := errors.New("synthetic sync failure")
	err = writeStateWithDirectory(path, next, func(string) (wakeJournalDirectory, error) {
		checkCursor(old.Cursor)
		return wakeTestDirectory{sync: func() error {
			checkCursor(next.Cursor)
			return syncErr
		}}, nil
	})
	if !errors.Is(err, errWakeJournalCommitUncertain) || !errors.Is(err, syncErr) {
		t.Fatalf("post-rename failure: %v", err)
	}
	// Visibility is not a durability proof; the writer could not report success.
	checkCursor(next.Cursor)
}
