package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sync"
)

// cursorStore keeps processed event positions and wake timing across helper
// restarts. First-seen workers can get an unread backlog wake once a state file
// exists. The inbox reminder cadence also follows retained messages.
type cursorStore struct {
	mu      sync.Mutex
	path    string
	cursors map[string]string
	// existed is false when no state file was found: the helper then only
	// records positions and skips the first-seen unread backlog wake.
	existed bool
	loadErr error
}

func openCursorStore(path string) *cursorStore {
	s := &cursorStore{path: path, cursors: map[string]string{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s
	}
	if err != nil {
		s.loadErr = err
		return s
	}
	var loaded map[string]string
	if err := json.Unmarshal(data, &loaded); err != nil || loaded == nil {
		s.loadErr = errors.New("unreadable wake cursors, preserving the original file")
		return s
	}
	s.cursors, s.existed = loaded, true
	return s
}

func (s *cursorStore) get(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursors[key]
}

func (s *cursorStore) set(key, cursor string) { _ = s.replace(key, cursor) }

// replace persists a complete state-file update before publishing it in memory.
func (s *cursorStore) replace(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if s.cursors[key] == value {
		return nil
	}
	next := maps.Clone(s.cursors)
	next[key] = value
	if err := savePrivateJSON(s.path, next); err != nil {
		return err
	}
	s.cursors = next
	return nil
}
func savePrivateJSON(path string, state any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(state)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
