//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func syncWakeDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Before the first journal is allowed to advance, persist the entries for
// its directory and any newly created ancestors. The caller holds the wake
// lock. Without a journal, existing components may be from a previous
// interrupted setup, so checking only this process's mkdirs is insufficient.
func ensureWakeJournalParentDurable(path string, syncDirectory func(string) error) error {
	if _, err := os.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	device, err := wakeDirectoryDevice(dir)
	if err != nil {
		return err
	}
	var parents []string
	for parent := filepath.Dir(dir); parent != dir; parent = filepath.Dir(dir) {
		parentDevice, err := wakeDirectoryDevice(parent)
		if err != nil {
			return err
		}
		// This protects application-created entries within the journal's
		// mounted filesystem, not the lifetime of the mount itself.
		if parentDevice != device {
			break
		}
		if len(parents) >= 128 {
			return errors.New("wake journal directory ancestry exceeds 128 levels")
		}
		parents = append(parents, parent)
		dir = parent
	}
	for i := len(parents) - 1; i >= 0; i-- {
		if err := syncDirectory(parents[i]); err != nil {
			return fmt.Errorf("persist wake journal directory: %w", err)
		}
	}
	return nil
}

func wakeDirectoryDevice(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return 0, errors.New("wake journal directory device unavailable")
	}
	return uint64(stat.Dev), nil
}
