package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/benhook1013/FireController/internal/client"
)

const maxPending = 512

type wakeState struct {
	Cursor  string                                  `json:"cursor"`
	Pending map[string]client.HostWakeAttentionItem `json:"pending"`
}

func lockState(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another helper owns this project's local wake state: %w", err)
	}
	return func() { _ = f.Close() }, nil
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
	tmp, err := os.CreateTemp(filepath.Dir(path), ".wake-*.tmp")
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
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
