package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/benhook1013/FireController/internal/client"
)

const maxPending = 512

var errWakeJournalCommitUncertain = errors.New("wake journal replaced but directory sync failed; durable state is uncertain")

type wakeJournalDirectory interface {
	Sync() error
	Close() error
}

type wakeState struct {
	Cursor  string                                  `json:"cursor"`
	Pending map[string]client.HostWakeAttentionItem `json:"pending"`
}

func readState(path string) (wakeState, error) {
	s := wakeState{Pending: map[string]client.HostWakeAttentionItem{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil {
		return s, err
	}
	if len(body) > 1<<20 || json.Unmarshal(body, &s) != nil || s.Pending == nil || len(s.Pending) > maxPending || len(s.Cursor) > 4096 {
		return s, errors.New("invalid wake journal; preserve it and check the configured state path")
	}
	return s, nil
}

// writeState durably advances the cursor together with any undelivered
// attention. Rename stays within this private local directory.
func writeState(path string, s wakeState) error {
	return writeStateWithDirectory(path, s, func(path string) (wakeJournalDirectory, error) {
		return os.Open(path)
	})
}

func writeStateWithDirectory(path string, s wakeState, openDirectory func(string) (wakeJournalDirectory, error)) error {
	parent := filepath.Dir(path)
	// Opening a writable but unreadable directory can fail. Discover that
	// before the existing journal can be replaced.
	dir, err := openDirectory(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	tmp, err := os.CreateTemp(parent, ".wake-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = json.NewEncoder(tmp).Encode(s); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// The replacement may be visible now even if persisting its name fails.
	// Do not roll it back or let callers retry with stale in-memory state.
	if err = dir.Sync(); err != nil {
		return fmt.Errorf("%w: %w", errWakeJournalCommitUncertain, err)
	}
	return nil
}
