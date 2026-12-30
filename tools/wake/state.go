package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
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
	existed     bool
	loadErr     error
	syncPending bool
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

// A rename is visible even if the directory sync then fails. Keep memory
// consistent with that file and retry the barrier even on an identical write.
func (s *cursorStore) replace(key, value string) error {
	return s.replaceWithSync(key, value, syncCursorDirectory)
}

func syncCursorDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows does not support File.Sync on directories.
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func (s *cursorStore) replaceWithSync(key, value string, syncDir func(string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if s.cursors[key] != value {
		next := maps.Clone(s.cursors)
		next[key] = value
		if err := s.save(next); err != nil {
			return err
		}
		s.cursors = next
		s.syncPending = true
	}
	if s.syncPending {
		if err := syncDir(filepath.Dir(s.path)); err != nil {
			return err
		}
		s.syncPending = false
	}
	return nil
}

func (s *cursorStore) save(next map[string]string) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".fc-wake-cursors-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	return nil
}
