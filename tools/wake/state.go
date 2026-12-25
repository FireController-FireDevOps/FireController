package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

const maxPending = 512

var errWakeJournalCommitUncertain = errors.New("wake journal replaced but directory sync failed; durable state is uncertain")

type wakeJournalDirectory interface {
	Sync() error
	Close() error
}

type wakeState struct {
	Cursor       string                                    `json:"cursor"`
	Pending      map[string]client.HostWakeAttentionItem   `json:"pending"`
	Alternatives map[string][]client.HostWakeAttentionItem `json:"-"`
}

// Version 2 writes the legacy pending field explicitly as null. Older
// readers initialize their map before decoding, so omission alone is
// accepted and could advance a cursor while dropping queued work.
type wakeStateV2 struct {
	Version       int                                       `json:"version"`
	LegacyPending map[string]client.HostWakeAttentionItem   `json:"pending"`
	Cursor        string                                    `json:"cursor"`
	Candidates    map[string]client.HostWakeAttentionItem   `json:"candidates"`
	Alternatives  map[string][]client.HostWakeAttentionItem `json:"alternatives,omitempty"`
}

func validWakeCandidates(s wakeState) bool {
	if s.Pending == nil || len(s.Cursor) > 4096 {
		return false
	}
	count := len(s.Pending)
	for worker, items := range s.Alternatives {
		count += len(items)
		if count > maxPending {
			return false
		}
		first, ok := s.Pending[worker]
		if !ok {
			return false
		}
		previous := first.Sequence
		for _, v := range items {
			if !sameWakeBinding(first, v) || v.Sequence <= v.ClaimGeneration || v.Sequence >= previous {
				return false
			}
			previous = v.Sequence
		}
	}
	return count <= maxPending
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
	var wire wakeStateV2
	invalid := errors.New("invalid wake journal; preserve it and check the configured state path")
	if len(body) > 1<<20 || json.Unmarshal(body, &wire) != nil {
		return s, invalid
	}
	switch wire.Version {
	case 0:
		s.Pending = nil
		if json.Unmarshal(body, &s) != nil {
			return s, invalid
		}
	case 2:
		s = wakeState{Cursor: wire.Cursor, Pending: wire.Candidates, Alternatives: wire.Alternatives}
	default:
		return s, invalid
	}
	if !validWakeCandidates(s) {
		return s, invalid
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
	var wire any = s
	if len(s.Alternatives) != 0 {
		wire = wakeStateV2{Version: 2, Cursor: s.Cursor, Candidates: s.Pending, Alternatives: s.Alternatives}
	}
	body, err := json.Marshal(wire)
	if err != nil || len(body)+1 > 1<<20 {
		_ = tmp.Close()
		return errors.New("wake journal exceeds its local encoding bound")
	}
	if _, err = tmp.Write(append(body, '\n')); err != nil {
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
