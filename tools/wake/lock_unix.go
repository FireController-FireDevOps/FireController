//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func lockState(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another helper owns this project's local wake state: %w", err)
		}
		return nil, fmt.Errorf("acquiring the project's local wake state lock failed: %w", err)
	}
	return func() { _ = f.Close() }, nil
}
